package arp

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	"github.com/Scalingo/link/v3/network/networkmock"
)

func TestEnsureAfterDeactivation(t *testing.T) {
	ctx := t.Context()
	iface := networkmock.NewMockInterface(gomock.NewController(t))
	p := &Plugin{
		netInterface: iface,
		config:       Config{ARPGratuitousCount: 3},
		ip:           "192.0.2.1/32",
	}
	iface.EXPECT().EnsureIP(ctx, p.ip).Return(nil)
	require.NoError(t, p.Activate(ctx))
	iface.EXPECT().RemoveIP(ctx, p.ip).Return(nil)
	require.NoError(t, p.Deactivate(ctx))

	// A periodic check queued before demotion must leave the address alone.
	require.NoError(t, p.Ensure(ctx))

	iface.EXPECT().EnsureIP(ctx, p.ip).Return(nil)
	require.NoError(t, p.Activate(ctx))
	iface.EXPECT().EnsureIP(gomock.Any(), p.ip).Return(nil)
	require.NoError(t, p.Ensure(ctx))
}
