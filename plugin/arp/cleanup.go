package arp

import (
	"bytes"
	"context"
	"net"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/vishvananda/netlink"

	"github.com/Scalingo/go-utils/errors/v3"
	"github.com/Scalingo/go-utils/logger"
	"github.com/Scalingo/link/v3/network"
)

// Cleanup is shared by all ARP managers on the configured interface.
type Cleanup struct {
	cidr  *net.IPNet
	iface network.Interface

	// A non-/32 address can become a secondary of a primary in the
	// cleanup range, even when the new address is outside that range.
	subnets  sync.RWMutex
	mu       sync.Mutex
	managers map[string]int
}

func newCleanup(ctx context.Context, cidr string, iface network.Interface) (*Cleanup, error) {
	if cidr == "" {
		return nil, nil
	}

	ip, subnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return nil, errors.Wrap(ctx, err, "parse ARP_MANAGED_CIDR")
	}
	if len(subnet.Mask) != net.IPv4len || !ip.Equal(subnet.IP) {
		return nil, errors.New(ctx, "ARP_MANAGED_CIDR must be an IPv4 network address with a prefix length")
	}

	return &Cleanup{cidr: subnet, iface: iface, managers: make(map[string]int)}, nil
}

// TrackManager protects the address even while the manager is in standby.
// Managers with different prefix lengths can share the same host IP.
func (p *Plugin) TrackManager() func() {
	c := p.cleanup
	if c == nil {
		return nil
	}

	c.mu.Lock()
	c.managers[p.hostIP]++
	c.mu.Unlock()

	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.managers[p.hostIP]--
		if c.managers[p.hostIP] == 0 {
			delete(c.managers, p.hostIP)
		}
	}
}

// Run starts cleanup once all saved endpoints have been scheduled.
func (c *Cleanup) Run(ctx context.Context) {
	ctx, log := logger.WithFieldToCtx(ctx, "plugin", Name)
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			err := c.sweep(ctx)
			if err != nil {
				log.WithError(err).Error("Fail to clean up unmanaged ARP addresses")
			}
		}
	}
}

func (c *Cleanup) sweep(ctx context.Context) error {
	c.subnets.Lock()
	defer c.subnets.Unlock()

	addrs, err := c.iface.ListIPs(ctx)
	if err != nil {
		return errors.Wrap(ctx, err, "list addresses for ARP cleanup")
	}

	log := logger.Get(ctx)
	for _, addr := range addrs {
		if ctx.Err() != nil {
			return nil
		}
		if len(addr.Mask) != net.IPv4len || !c.cidr.Contains(addr.IP) || hasSecondaries(addr, addrs) {
			continue
		}

		// A new manager must not activate between the check and deletion.
		c.mu.Lock()
		if c.managers[addr.IP.String()] != 0 {
			c.mu.Unlock()
			continue
		}
		err = c.iface.RemoveIP(ctx, addr.IPNet.String())
		c.mu.Unlock()
		if err != nil {
			log.WithError(err).Error("Fail to remove unmanaged ARP address")
		} else {
			log.Info("Removed unmanaged ARP address")
		}
	}
	return nil
}

// Linux can drop secondary IPv4 addresses along with their primary. Leave
// the primary for a later sweep until its subnet has no secondaries.
func hasSecondaries(addr netlink.Addr, addrs []netlink.Addr) bool {
	if ones, bits := addr.Mask.Size(); ones == bits || addr.Flags&syscall.IFA_F_SECONDARY != 0 {
		return false
	}
	return slices.ContainsFunc(addrs, func(other netlink.Addr) bool {
		return other.Flags&syscall.IFA_F_SECONDARY != 0 && bytes.Equal(addr.Mask, other.Mask) && addr.Contains(other.IP)
	})
}
