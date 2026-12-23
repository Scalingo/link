package network

import (
	"context"
	"fmt"
	"syscall"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
	"github.com/vishvananda/netlink"
	"go.uber.org/mock/gomock"
)

func TestRemoveIP(t *testing.T) {
	const ip = "192.0.2.1/32"
	addr, err := netlink.ParseAddr(ip)
	require.NoError(t, err)

	for _, test := range []struct {
		name    string
		results []error
		wantErr error
	}{
		{name: "delete without listing addresses", results: []error{nil}},
		{name: "already absent", results: []error{fmt.Errorf("delete: %w", syscall.EADDRNOTAVAIL)}},
		{name: "retry interrupted deletion", results: []error{syscall.EINTR, nil}},
		{name: "already gone on retry", results: []error{syscall.ENOBUFS, syscall.EADDRNOTAVAIL}},
		{name: "stop on socket timeout", results: []error{syscall.EAGAIN}, wantErr: syscall.EAGAIN},
		{name: "stop on permission error", results: []error{syscall.EPERM}, wantErr: syscall.EPERM},
		{name: "limit retries", results: []error{syscall.ENOBUFS, syscall.ENOBUFS, syscall.ENOBUFS}, wantErr: syscall.ENOBUFS},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				handle := NewMockaddressHandle(gomock.NewController(t))
				iface := NetInterface{link: &netlink.Dummy{}, handle: handle}
				for _, result := range test.results {
					handle.EXPECT().AddrDel(iface.link, addr).Return(result)
				}

				err := iface.RemoveIP(t.Context(), ip)
				require.ErrorIs(t, err, test.wantErr)
			})
		})
	}
}

func TestHasIPRetriesInterruptedDump(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handle := NewMockaddressHandle(gomock.NewController(t))
		iface := NetInterface{link: &netlink.Dummy{}, handle: handle}
		addr, err := netlink.ParseAddr("192.0.2.1/32")
		require.NoError(t, err)

		// The requested address appears only in the incomplete dump.
		handle.EXPECT().AddrList(iface.link, netlink.FAMILY_ALL).Return([]netlink.Addr{*addr}, netlink.ErrDumpInterrupted)
		handle.EXPECT().AddrList(iface.link, netlink.FAMILY_ALL).Return(nil, nil)

		present, err := iface.hasIP(t.Context(), addr)
		require.NoError(t, err)
		require.False(t, present)
	})
}

func TestHasIPRejectsRepeatedlyInterruptedDump(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handle := NewMockaddressHandle(gomock.NewController(t))
		iface := NetInterface{link: &netlink.Dummy{}, handle: handle}
		handle.EXPECT().AddrList(iface.link, netlink.FAMILY_ALL).Return(nil, netlink.ErrDumpInterrupted).Times(3)

		err := iface.EnsureIP(t.Context(), "192.0.2.1/32")
		require.ErrorIs(t, err, netlink.ErrDumpInterrupted)
	})
}

func TestRemoveIPStopsRetryingOnCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		handle := NewMockaddressHandle(gomock.NewController(t))
		iface := NetInterface{link: &netlink.Dummy{}, handle: handle}
		handle.EXPECT().AddrDel(iface.link, gomock.Any()).Return(syscall.EINTR)
		ctx, cancel := context.WithCancel(t.Context())
		result := make(chan error, 1)
		go func() {
			result <- iface.RemoveIP(ctx, "192.0.2.1/32")
		}()
		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-result, context.Canceled)
	})
}
