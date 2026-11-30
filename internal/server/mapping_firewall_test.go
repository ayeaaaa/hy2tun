package server

import (
	"io"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/require"

	"hy2tun/internal/view"
)

type fakeFirewallOpener struct {
	opened []string
	closed int
}

func (f *fakeFirewallOpener) Open(protocol string, port int) (io.Closer, error) {
	f.opened = append(f.opened, protocol)
	return closerFunc(func() error {
		f.closed++
		return nil
	}), nil
}

func (f *fakeFirewallOpener) Close() error { return nil }

type closerFunc func() error

func (f closerFunc) Close() error { return f() }

func TestMappingFirewallOpensPublicAndSkipsLocal(t *testing.T) {
	fw := &fakeFirewallOpener{}
	manager := newMappingManager(nil, nil, slog.Default(), "", nil, nil)
	manager.firewall = fw

	public := &mappingListenerSet{}
	require.NoError(t, manager.attachFirewall("tcp", view.ExposurePublic, 25022, public))
	require.Equal(t, []string{"tcp"}, fw.opened)
	require.NoError(t, public.Close())
	require.Equal(t, 1, fw.closed)

	local := &mappingListenerSet{}
	require.NoError(t, manager.attachFirewall("udp", view.ExposureLocal, 25053, local))
	require.Equal(t, []string{"tcp"}, fw.opened)
	require.NoError(t, local.Close())
	require.Equal(t, 1, fw.closed)
}
