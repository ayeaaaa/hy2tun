//go:build linux

package firewall

import (
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
)

const autoOpenComment = "hy2tun auto-open"

var errNoFirewallBackend = errors.New("firewall auto-open: no iptables/ip6tables binary found")

// AutoOpen adds and removes host INPUT accept rules for dynamically bound
// public ports. It is intentionally opt-in; it never changes cloud security
// groups, and requires a firewall backend capable of iptables-compatible
// commands.
type AutoOpen struct {
	runner commandRunner
	log    *slog.Logger

	mu    sync.Mutex
	rules map[autoRuleKey]*autoRule
}

type autoRuleKey struct {
	protocol string
	port     int
}

type autoRule struct {
	refs    int
	closers *closerFuncs
}

type autoRuleCloser struct {
	owner *AutoOpen
	key   autoRuleKey
	once  sync.Once
	err   error
}

// NewAutoOpen detects usable iptables/ip6tables binaries. It returns an error
// when the opt-in switch is enabled but no supported backend exists.
func NewAutoOpen(log *slog.Logger) (*AutoOpen, error) {
	if log == nil {
		log = slog.Default()
	}
	return newAutoOpenWithRunner(osCommandRunner{}, log)
}

func newAutoOpenWithRunner(r commandRunner, log *slog.Logger) (*AutoOpen, error) {
	if r == nil {
		return nil, errNoFirewallBackend
	}
	if log == nil {
		log = slog.Default()
	}
	var binaries []string
	for _, name := range []string{"iptables", "ip6tables"} {
		if _, err := r.LookPath(name); err == nil {
			binaries = append(binaries, name)
		}
	}
	if len(binaries) == 0 {
		return nil, errNoFirewallBackend
	}
	return &AutoOpen{
		runner: &binaryRunner{base: r, binaries: binaries},
		log:    log,
		rules:  make(map[autoRuleKey]*autoRule),
	}, nil
}

// Open adds a host INPUT accept rule for one protocol and port. Returns a
// closer that removes the rule when the last reference is closed.
func (a *AutoOpen) Open(protocol string, port int) (io.Closer, error) {
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	if protocol != "tcp" && protocol != "udp" {
		return nil, &unsupportedProtocolError{protocol: protocol}
	}
	if port < 1 || port > 65535 {
		return nil, &invalidPortError{port: port}
	}
	if a == nil {
		return nil, errNoFirewallBackend
	}
	key := autoRuleKey{protocol: protocol, port: port}
	a.mu.Lock()
	defer a.mu.Unlock()
	if existing := a.rules[key]; existing != nil {
		existing.refs++
		return &autoRuleCloser{owner: a, key: key}, nil
	}
	closers := &closerFuncs{}
	for _, bin := range a.runner.(*binaryRunner).binaries {
		args := []string{"-I", "INPUT", "-p", protocol, "--dport", strconv.Itoa(port),
			"-m", "comment", "--comment", autoOpenComment, "-j", "ACCEPT"}
		if err := a.runner.Run(bin, args...); err != nil {
			_ = closers.Close()
			return nil, err
		}
		binCopy := bin
		closers.add(func() {
			_ = a.runner.Run(binCopy, "-D", "INPUT", "-p", protocol, "--dport", strconv.Itoa(port),
				"-m", "comment", "--comment", autoOpenComment, "-j", "ACCEPT")
		})
	}
	a.rules[key] = &autoRule{refs: 1, closers: closers}
	a.log.Info("firewall auto-open enabled", "protocol", protocol, "port", port)
	return &autoRuleCloser{owner: a, key: key}, nil
}

// Close removes every rule still owned by the opener. Individual listeners
// normally close their own rules first; this is a shutdown safety net.
func (a *AutoOpen) Close() error {
	if a == nil {
		return nil
	}
	a.mu.Lock()
	rules := a.rules
	a.rules = make(map[autoRuleKey]*autoRule)
	a.mu.Unlock()
	var errs []error
	for _, rule := range rules {
		if err := rule.closers.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return errs[0]
}

func (c *autoRuleCloser) Close() error {
	if c == nil || c.owner == nil {
		return nil
	}
	c.once.Do(func() {
		c.owner.mu.Lock()
		rule := c.owner.rules[c.key]
		if rule == nil {
			c.owner.mu.Unlock()
			return
		}
		rule.refs--
		if rule.refs > 0 {
			c.owner.mu.Unlock()
			return
		}
		delete(c.owner.rules, c.key)
		c.owner.mu.Unlock()
		c.err = rule.closers.Close()
	})
	return c.err
}

type binaryRunner struct {
	base     commandRunner
	binaries []string
}

func (r *binaryRunner) LookPath(file string) (string, error) { return r.base.LookPath(file) }

func (r *binaryRunner) Run(name string, args ...string) error {
	return r.base.Run(name, args...)
}

type unsupportedProtocolError struct{ protocol string }

func (e *unsupportedProtocolError) Error() string {
	return "firewall auto-open: unsupported protocol " + e.protocol
}

type invalidPortError struct{ port int }

func (e *invalidPortError) Error() string {
	return "firewall auto-open: invalid port " + strconv.Itoa(e.port)
}
