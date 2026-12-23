package arp

import (
	"context"
	"strings"
	"sync"

	"github.com/Scalingo/go-utils/errors/v3"
	"github.com/Scalingo/go-utils/logger"
	"github.com/Scalingo/link/v3/models"
	"github.com/Scalingo/link/v3/network"
)

type Plugin struct {
	config       Config
	netInterface network.Interface

	endpoint     models.Endpoint
	ip           string
	cleanup      *Cleanup
	hostIP       string
	sharedSubnet bool

	// Serialize the periodic Ensure loop with state changes so a retry cannot
	// add the address back after deactivation.
	mu        sync.Mutex
	active    bool
	garpCount int
}

func (p *Plugin) ensureIP(ctx context.Context) error {
	if p.sharedSubnet {
		p.cleanup.subnets.RLock()
		defer p.cleanup.subnets.RUnlock()
	}
	return p.netInterface.EnsureIP(ctx, p.ip)
}

func (p *Plugin) Activate(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.active = true
	p.garpCount = 0
	err := p.ensureIP(ctx)
	if err != nil {
		return errors.Wrap(ctx, err, "activate IP on network interface")
	}
	return nil
}

func (p *Plugin) Deactivate(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.active = false
	err := p.netInterface.RemoveIP(ctx, p.ip)
	if err != nil {
		return errors.Wrap(ctx, err, "disable IP on network interface")
	}
	return nil
}

func (p *Plugin) Ensure(ctx context.Context) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	if !p.active {
		return nil
	}

	ctx, log := logger.WithFieldToCtx(ctx, "plugin", "arp")

	if p.garpCount >= p.config.ARPGratuitousCount {
		log.Debug("All gratuitous ARP requests sent for this activation")
		return nil
	}

	log.Info("Send gratuitous ARP request")
	err := p.ensureIP(ctx)
	if err != nil {
		return errors.Wrap(ctx, err, "send gratuitous ARP")
	}
	p.garpCount++

	return nil
}

func (p *Plugin) ElectionKey(_ context.Context) string {
	return strings.ReplaceAll(p.ip, "/", "_")
}
