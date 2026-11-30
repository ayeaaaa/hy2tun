//go:build linux

package firewall

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAutoOpenAddsAndRemovesRules(t *testing.T) {
	runner := &fakeRunner{paths: map[string]bool{"iptables": true, "ip6tables": true}}
	opener, err := newAutoOpenWithRunner(runner, slog.Default())
	require.NoError(t, err)

	first, err := opener.Open("tcp", 24443)
	require.NoError(t, err)
	require.Len(t, runner.cmds, 2)
	for _, cmd := range runner.cmds {
		require.Contains(t, strings.Join(cmd, " "), "-I INPUT -p tcp --dport 24443")
	}

	second, err := opener.Open("tcp", 24443)
	require.NoError(t, err)
	require.Len(t, runner.cmds, 2, "same protocol/port must share one rule set")

	require.NoError(t, first.Close())
	require.Len(t, runner.cmds, 2, "one reference must remain")
	require.NoError(t, second.Close())
	require.Len(t, runner.cmds, 4)
	for _, cmd := range runner.cmds[2:] {
		require.Contains(t, strings.Join(cmd, " "), "-D INPUT -p tcp --dport 24443")
	}
}

func TestAutoOpenRejectsInvalidInputAndMissingBackend(t *testing.T) {
	runner := &fakeRunner{paths: map[string]bool{"iptables": true}}
	opener, err := newAutoOpenWithRunner(runner, slog.Default())
	require.NoError(t, err)
	_, err = opener.Open("sctp", 24443)
	require.ErrorContains(t, err, "unsupported protocol")
	_, err = opener.Open("tcp", 0)
	require.ErrorContains(t, err, "invalid port")

	_, err = newAutoOpenWithRunner(&fakeRunner{paths: map[string]bool{}}, slog.Default())
	require.ErrorIs(t, err, errNoFirewallBackend)
}
