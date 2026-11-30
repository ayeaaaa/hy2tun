//go:build linux

package firewall

import (
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestAutoOpenPrefersFW4OnOpenWrt(t *testing.T) {
	runner := &fakeRunner{
		paths: map[string]bool{"fw4": true, "nft": true, "iptables": true, "ip6tables": true},
		outputs: map[string]string{
			"nft -a list chain inet fw4 input": "tcp dport 24443 counter packets 0 bytes 0 accept comment \"hy2tun-auto-open-tcp-24443\" # handle 42\n",
		},
	}
	opener, err := newAutoOpenWithRunner(runner, slog.Default())
	require.NoError(t, err)
	closer, err := opener.Open("tcp", 24443)
	require.NoError(t, err)

	insert := commandContaining(t, runner.cmds, "nft insert rule inet fw4 input")
	require.Contains(t, strings.Join(insert, " "), "tcp dport 24443")
	require.Contains(t, strings.Join(insert, " "), "accept")
	require.Contains(t, strings.Join(insert, " "), "hy2tun-auto-open-tcp-24443")
	require.Contains(t, commandKeys(runner.cmds), "nft -a list chain inet fw4 input")

	require.NoError(t, closer.Close())
	remove := commandContaining(t, runner.cmds, "nft delete rule inet fw4 input")
	require.Contains(t, strings.Join(remove, " "), "handle 42")
}

func TestAutoOpenUsesGenericNFTWhenNoIPTables(t *testing.T) {
	runner := &fakeRunner{
		paths: map[string]bool{"nft": true},
		fail: map[string]error{
			"nft list table inet fw4": errors.New("table not found"),
		},
		outputs: map[string]string{
			"nft -a list chain inet hy2tun_auto input": "tcp dport 25022 counter packets 0 bytes 0 accept comment \"hy2tun-auto-open-tcp-25022\" # handle 7\n",
		},
	}
	opener, err := newAutoOpenWithRunner(runner, slog.Default())
	require.NoError(t, err)
	closer, err := opener.Open("tcp", 25022)
	require.NoError(t, err)
	keys := commandKeys(runner.cmds)
	require.Contains(t, keys, "nft add table inet hy2tun_auto")
	require.True(t, containsCommandPrefix(keys, "nft add chain inet hy2tun_auto input"))
	require.NotContains(t, keys, "iptables -I INPUT")

	require.NoError(t, closer.Close())
	remove := commandContaining(t, runner.cmds, "nft delete rule inet hy2tun_auto input")
	require.Contains(t, strings.Join(remove, " "), "handle 7")
	require.NoError(t, opener.Close())
	require.Contains(t, commandKeys(runner.cmds), "nft delete table inet hy2tun_auto")
}

func commandKeys(cmds [][]string) []string {
	keys := make([]string, 0, len(cmds))
	for _, cmd := range cmds {
		keys = append(keys, strings.Join(cmd, " "))
	}
	return keys
}

func containsCommandPrefix(keys []string, prefix string) bool {
	for _, key := range keys {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

func commandContaining(t *testing.T, cmds [][]string, prefix string) []string {
	t.Helper()
	for _, cmd := range cmds {
		if strings.HasPrefix(strings.Join(cmd, " "), prefix) {
			return cmd
		}
	}
	t.Fatalf("command %q not found in %v", prefix, commandKeys(cmds))
	return nil
}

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
