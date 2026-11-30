//go:build linux

package firewall

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
)

const autoOpenComment = "hy2tun-auto-open"

var errNoFirewallBackend = errors.New("firewall auto-open: no usable nftables or iptables/ip6tables backend found")

// autoBackend owns the platform-specific rule primitives used by AutoOpen.
type autoBackend interface {
	Name() string
	Add(protocol string, port int) (io.Closer, error)
	Close() error
}

// AutoOpen adds and removes host INPUT accept rules for dynamically bound
// public ports. It is intentionally opt-in; it never changes cloud security
// groups. On OpenWrt it prefers the fw4 nftables table, falling back to
// iptables/ip6tables on legacy systems and then to a dedicated nftables table
// on nft-only hosts.
type AutoOpen struct {
	backend autoBackend
	log     *slog.Logger

	mu    sync.Mutex
	rules map[autoRuleKey]*autoRule
}

type autoRuleKey struct {
	protocol string
	port     int
}

type autoRule struct {
	refs   int
	closer io.Closer
}

type autoRuleCloser struct {
	owner *AutoOpen
	key   autoRuleKey
	once  sync.Once
	err   error
}

// NewAutoOpen detects a usable firewall backend. It returns an error when the
// opt-in switch is enabled but no supported backend exists.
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
	backend, err := detectAutoBackend(r)
	if err != nil {
		return nil, err
	}
	log.Info("firewall auto-open backend selected", "backend", backend.Name())
	return &AutoOpen{backend: backend, log: log, rules: make(map[autoRuleKey]*autoRule)}, nil
}

func detectAutoBackend(r commandRunner) (autoBackend, error) {
	// OpenWrt 22.03+ uses fw4, whose input chain is in the inet fw4 table.
	// Prefer it over the iptables compatibility binaries that may also be
	// installed.
	if _, err := r.LookPath("fw4"); err == nil {
		if _, err := r.LookPath("nft"); err == nil && r.Run("nft", "list", "table", "inet", "fw4") == nil {
			return &nftFW4AutoBackend{runner: r}, nil
		}
	}

	var iptablesBins []string
	for _, name := range []string{"iptables", "ip6tables"} {
		if _, err := r.LookPath(name); err == nil {
			iptablesBins = append(iptablesBins, name)
		}
	}
	if len(iptablesBins) > 0 {
		return &iptablesAutoBackend{runner: r, binaries: iptablesBins}, nil
	}

	if _, err := r.LookPath("nft"); err == nil {
		return &nftGenericAutoBackend{runner: r}, nil
	}
	return nil, errNoFirewallBackend
}

// Open adds a host INPUT accept rule for one protocol and port. It returns a
// closer that removes the rule when the last reference is closed.
func (a *AutoOpen) Open(protocol string, port int) (io.Closer, error) {
	protocol = strings.ToLower(strings.TrimSpace(protocol))
	if protocol != "tcp" && protocol != "udp" {
		return nil, &unsupportedProtocolError{protocol: protocol}
	}
	if port < 1 || port > 65535 {
		return nil, &invalidPortError{port: port}
	}
	if a == nil || a.backend == nil {
		return nil, errNoFirewallBackend
	}
	key := autoRuleKey{protocol: protocol, port: port}
	a.mu.Lock()
	defer a.mu.Unlock()
	if existing := a.rules[key]; existing != nil {
		existing.refs++
		return &autoRuleCloser{owner: a, key: key}, nil
	}
	closer, err := a.backend.Add(protocol, port)
	if err != nil {
		return nil, err
	}
	a.rules[key] = &autoRule{refs: 1, closer: closer}
	a.log.Info("firewall auto-open enabled", "protocol", protocol, "port", port, "backend", a.backend.Name())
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
	backend := a.backend
	a.mu.Unlock()
	var errs []error
	for _, rule := range rules {
		if err := rule.closer.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if backend != nil {
		if err := backend.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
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
		c.err = rule.closer.Close()
	})
	return c.err
}

// iptablesAutoBackend adds rules to the legacy INPUT chain. It covers systems
// with iptables/ip6tables but no fw4 table.
type iptablesAutoBackend struct {
	runner   commandRunner
	binaries []string
}

func (b *iptablesAutoBackend) Name() string { return "iptables" }

func (b *iptablesAutoBackend) Add(protocol string, port int) (io.Closer, error) {
	comment := autoRuleComment(protocol, port)
	cleanup := &closerFuncs{}
	portText := strconv.Itoa(port)
	for _, bin := range b.binaries {
		args := []string{"-I", "INPUT", "-p", protocol, "--dport", portText,
			"-m", "comment", "--comment", comment, "-j", "ACCEPT"}
		if err := b.runner.Run(bin, args...); err != nil {
			_ = cleanup.Close()
			return nil, err
		}
		binCopy := bin
		cleanup.add(func() {
			_ = b.runner.Run(binCopy, "-D", "INPUT", "-p", protocol, "--dport", portText,
				"-m", "comment", "--comment", comment, "-j", "ACCEPT")
		})
	}
	return cleanup, nil
}

func (b *iptablesAutoBackend) Close() error { return nil }

// nftFW4AutoBackend inserts rules at the top of OpenWrt fw4's input chain.
// The inet family covers IPv4 and IPv6 with one rule.
type nftFW4AutoBackend struct {
	runner commandRunner
}

func (b *nftFW4AutoBackend) Name() string { return "nftables-fw4" }

func (b *nftFW4AutoBackend) Add(protocol string, port int) (io.Closer, error) {
	comment := autoRuleComment(protocol, port)
	if err := b.runner.Run("nft", "insert", "rule", "inet", "fw4", "input",
		protocol, "dport", strconv.Itoa(port), "counter", "accept", "comment", comment); err != nil {
		return nil, err
	}
	handle, err := findNFTHandle(b.runner, "inet", "fw4", "input", comment)
	if err != nil {
		return nil, err
	}
	return closerFunc(func() error {
		return b.runner.Run("nft", "delete", "rule", "inet", "fw4", "input", "handle", strconv.Itoa(handle))
	}), nil
}

func (b *nftFW4AutoBackend) Close() error { return nil }

// nftGenericAutoBackend creates a small independent table for nft-only hosts
// that do not use fw4. The base chain sits before the normal filter hook.
type nftGenericAutoBackend struct {
	runner commandRunner
	mu     sync.Mutex
	ready  bool
}

const autoNFTTable = "hy2tun_auto"

func (b *nftGenericAutoBackend) Name() string { return "nftables" }

func (b *nftGenericAutoBackend) ensure() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ready {
		return nil
	}
	// The fixed table name is ours; remove a stale copy after a crash before
	// creating the fresh chain.
	_ = b.runner.Run("nft", "delete", "table", "inet", autoNFTTable)
	if err := b.runner.Run("nft", "add", "table", "inet", autoNFTTable); err != nil {
		return err
	}
	if err := b.runner.Run("nft", "add", "chain", "inet", autoNFTTable, "input",
		"{", "type", "filter", "hook", "input", "priority", "-150;", "policy", "accept;", "}"); err != nil {
		_ = b.runner.Run("nft", "delete", "table", "inet", autoNFTTable)
		return err
	}
	b.ready = true
	return nil
}

func (b *nftGenericAutoBackend) Add(protocol string, port int) (io.Closer, error) {
	if err := b.ensure(); err != nil {
		return nil, err
	}
	comment := autoRuleComment(protocol, port)
	if err := b.runner.Run("nft", "insert", "rule", "inet", autoNFTTable, "input",
		protocol, "dport", strconv.Itoa(port), "counter", "accept", "comment", comment); err != nil {
		return nil, err
	}
	handle, err := findNFTHandle(b.runner, "inet", autoNFTTable, "input", comment)
	if err != nil {
		return nil, err
	}
	return closerFunc(func() error {
		return b.runner.Run("nft", "delete", "rule", "inet", autoNFTTable, "input", "handle", strconv.Itoa(handle))
	}), nil
}

func (b *nftGenericAutoBackend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.ready {
		return nil
	}
	b.ready = false
	return b.runner.Run("nft", "delete", "table", "inet", autoNFTTable)
}

func autoRuleComment(protocol string, port int) string {
	return fmt.Sprintf("%s-%s-%d", autoOpenComment, protocol, port)
}

func findNFTHandle(r commandRunner, family, table, chain, comment string) (int, error) {
	out, err := r.Output("nft", "-a", "list", "chain", family, table, chain)
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(out, "\n") {
		if !strings.Contains(line, comment) {
			continue
		}
		idx := strings.LastIndex(line, "# handle ")
		if idx < 0 {
			continue
		}
		fields := strings.Fields(line[idx+len("# handle "):])
		if len(fields) == 0 {
			continue
		}
		handle, err := strconv.Atoi(fields[0])
		if err != nil {
			continue
		}
		return handle, nil
	}
	return 0, fmt.Errorf("firewall auto-open: nft rule handle not found for %s", comment)
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }

type unsupportedProtocolError struct{ protocol string }

func (e *unsupportedProtocolError) Error() string {
	return "firewall auto-open: unsupported protocol " + e.protocol
}

type invalidPortError struct{ port int }

func (e *invalidPortError) Error() string {
	return "firewall auto-open: invalid port " + strconv.Itoa(e.port)
}
