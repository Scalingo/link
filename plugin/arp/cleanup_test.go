package arp

import (
	"context"
	"encoding/json"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/vishvananda/netlink"
	"go.uber.org/mock/gomock"

	"github.com/Scalingo/link/v3/models"
	"github.com/Scalingo/link/v3/network/networkmock"
)

func TestManagedCIDR(t *testing.T) {
	cleanup, err := newCleanup(t.Context(), "", nil)
	require.NoError(t, err)
	require.Nil(t, cleanup)

	for _, cidr := range []string{"10.20.0.0", "10.20.0.1/16", "10.20.0.0/33", "2001:db8::/32"} {
		t.Run(cidr, func(t *testing.T) {
			cleanup, err := newCleanup(t.Context(), cidr, nil)
			require.ErrorContains(t, err, "ARP_MANAGED_CIDR")
			require.Nil(t, cleanup)
		})
	}
}

func addresses(t *testing.T, ips ...string) []netlink.Addr {
	t.Helper()
	var addrs []netlink.Addr
	for _, ip := range ips {
		addr, err := netlink.ParseAddr(ip)
		require.NoError(t, err)
		addrs = append(addrs, *addr)
	}
	return addrs
}

func TestCleanupProtectsManagersUntilTheyStop(t *testing.T) {
	ctx := t.Context()
	iface := networkmock.NewMockInterface(gomock.NewController(t))
	cleanup, err := newCleanup(ctx, "10.20.0.0/16", iface)
	require.NoError(t, err)
	factory := Factory{netInterface: iface, cleanup: cleanup}

	legacy, err := factory.Create(ctx, models.Endpoint{IP: "10.20.0.1/32"})
	require.NoError(t, err)
	current, err := factory.Create(ctx, models.Endpoint{PluginConfig: json.RawMessage(`{"ip":"10.20.0.1/24"}`)})
	require.NoError(t, err)
	// Creating a plugin without scheduling a manager must not protect the IP.
	_, err = factory.Create(ctx, models.Endpoint{IP: "10.20.0.2/32"})
	require.NoError(t, err)

	legacyPlugin, ok := legacy.(*Plugin)
	require.True(t, ok)
	currentPlugin, ok := current.(*Plugin)
	require.True(t, ok)
	stopLegacy := legacyPlugin.TrackManager()
	stopCurrent := currentPlugin.TrackManager()
	addrs := addresses(t, "10.20.0.1/28", "10.20.0.2/24", "10.21.0.1/32", "2001:db8::1/128")
	iface.EXPECT().ListIPs(ctx).Return(addrs, nil)
	iface.EXPECT().RemoveIP(ctx, "10.20.0.2/24")
	require.NoError(t, cleanup.sweep(ctx))

	stopCurrent()
	iface.EXPECT().ListIPs(ctx).Return(addrs[:1], nil)
	require.NoError(t, cleanup.sweep(ctx))

	stopLegacy()
	iface.EXPECT().ListIPs(ctx).Return(addrs[:1], nil)
	iface.EXPECT().RemoveIP(ctx, "10.20.0.1/28")
	require.NoError(t, cleanup.sweep(ctx))
}

func TestCleanupProtectsSecondaryOutsideRange(t *testing.T) {
	ctx := t.Context()
	iface := networkmock.NewMockInterface(gomock.NewController(t))
	cleanup, err := newCleanup(ctx, "10.20.0.0/25", iface)
	require.NoError(t, err)

	addrs := addresses(t, "10.20.0.1/24", "10.20.0.2/24", "10.20.0.200/24")
	addrs[1].Flags = syscall.IFA_F_SECONDARY
	addrs[2].Flags = syscall.IFA_F_SECONDARY
	iface.EXPECT().ListIPs(ctx).Return(addrs, nil)
	iface.EXPECT().RemoveIP(ctx, "10.20.0.2/24")
	require.NoError(t, cleanup.sweep(ctx))

	iface.EXPECT().ListIPs(ctx).Return([]netlink.Addr{addrs[0], addrs[2]}, nil)
	require.NoError(t, cleanup.sweep(ctx))
}

func TestCleanupSerializesPrimaryRemovalWithSecondaryActivation(t *testing.T) {
	ctx := t.Context()
	iface := networkmock.NewMockInterface(gomock.NewController(t))
	cleanup, err := newCleanup(ctx, "10.20.0.0/25", iface)
	require.NoError(t, err)
	factory := Factory{netInterface: iface, cleanup: cleanup}
	secondary, err := factory.Create(ctx, models.Endpoint{IP: "10.20.0.200/24"})
	require.NoError(t, err)

	// Check both sides of the lock at the network calls without relying on
	// which goroutine the scheduler runs first.
	iface.EXPECT().EnsureIP(ctx, "10.20.0.200/24").Do(func(context.Context, string) {
		require.False(t, cleanup.subnets.TryLock())
	})
	require.NoError(t, secondary.Activate(ctx))

	addrs := addresses(t, "10.20.0.1/24")
	iface.EXPECT().ListIPs(ctx).Do(func(context.Context) {
		require.False(t, cleanup.subnets.TryRLock())
	}).Return(addrs, nil)
	iface.EXPECT().RemoveIP(ctx, "10.20.0.1/24").Do(func(context.Context, string) {
		require.False(t, cleanup.subnets.TryRLock())
	})
	require.NoError(t, cleanup.sweep(ctx))
}

func TestCleanupLoopRecoversFromErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		iface := networkmock.NewMockInterface(gomock.NewController(t))
		cleanup, err := newCleanup(ctx, "10.20.0.0/16", iface)
		require.NoError(t, err)

		addrs := addresses(t, "10.20.0.1/32", "10.20.255.254/32")
		gomock.InOrder(
			iface.EXPECT().ListIPs(gomock.Any()).Return(addrs, syscall.EINTR),
			iface.EXPECT().ListIPs(gomock.Any()).Return(addrs, nil),
			iface.EXPECT().RemoveIP(gomock.Any(), "10.20.0.1/32").Return(syscall.EPERM),
			iface.EXPECT().RemoveIP(gomock.Any(), "10.20.255.254/32"),
		)
		go cleanup.Run(ctx)
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		cancel()
		synctest.Wait()
		time.Sleep(time.Minute)
	})
}
