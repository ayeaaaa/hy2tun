//go:build !linux

package firewall

import (
	"errors"
	"io"
	"log/slog"
)

var errNoFirewallBackend = errors.New("firewall auto-open is supported only on Linux")

// AutoOpen is a no-op type on non-Linux platforms so the server config and
// interfaces remain buildable everywhere. Enabling auto_open on these
// platforms fails at startup.
type AutoOpen struct{}

func NewAutoOpen(*slog.Logger) (*AutoOpen, error) { return nil, errNoFirewallBackend }

func (a *AutoOpen) Open(string, int) (io.Closer, error) { return nil, errNoFirewallBackend }
func (a *AutoOpen) Close() error                        { return nil }
