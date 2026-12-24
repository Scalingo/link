package arp

import (
	"context"
	"encoding/json"

	"github.com/kelseyhightower/envconfig"
	"github.com/vishvananda/netlink"

	"github.com/Scalingo/go-utils/errors/v3"
	"github.com/Scalingo/link/v3/api"
	"github.com/Scalingo/link/v3/models"
	"github.com/Scalingo/link/v3/network"
	"github.com/Scalingo/link/v3/plugin"
)

const Name = api.PluginARP

type Config struct {
	// Number of gratuitous ARP (GARP) packets sent when the state becomes 'ACTIVATED'
	ARPGratuitousCount int    `envconfig:"ARP_GRATUITOUS_COUNT" default:"3"`
	Interface          string `envconfig:"INTERFACE"`
	ManagedCIDR        string `envconfig:"ARP_MANAGED_CIDR"`
}

func Register(ctx context.Context, registry plugin.Registry) (*Cleanup, error) {
	var config Config
	err := envconfig.Process("", &config)
	if err != nil {
		return nil, errors.Wrap(ctx, err, "parse environment")
	}

	i, err := network.NewNetworkInterfaceFromName(ctx, config.Interface)
	if err != nil {
		return nil, errors.Wrap(ctx, err, "get network interface")
	}

	cleanup, err := newCleanup(ctx, config.ManagedCIDR, i)
	if err != nil {
		return nil, errors.Wrap(ctx, err, "configure ARP cleanup")
	}
	registry.Register(ctx, Name, Factory{
		config:       config,
		netInterface: i,
		cleanup:      cleanup,
	})

	return cleanup, nil
}

type Factory struct {
	config       Config
	netInterface network.Interface
	cleanup      *Cleanup
}

type PluginConfig = api.ARPPluginConfig

func (f Factory) Create(ctx context.Context, endpoint models.Endpoint) (plugin.Plugin, error) {
	var cfg PluginConfig

	if endpoint.PluginConfig != nil {
		err := json.Unmarshal(endpoint.PluginConfig, &cfg)
		if err != nil {
			return nil, errors.Wrap(ctx, err, "unmarshal plugin config")
		}
	} else { // Retro compatibility
		if endpoint.IP == "" {
			return nil, errors.New(ctx, "invalid plugin config: empty")
		}
		cfg.IP = endpoint.IP
	}

	p := &Plugin{
		endpoint:     endpoint,
		ip:           cfg.IP,
		config:       f.config,
		garpCount:    0,
		netInterface: f.netInterface,
	}
	if f.cleanup != nil {
		addr, err := netlink.ParseAddr(cfg.IP)
		if err != nil {
			return nil, errors.Wrap(ctx, err, "parse managed IP")
		}
		p.cleanup = f.cleanup
		p.hostIP = addr.IP.String()
		ones, bits := addr.Mask.Size()
		p.sharedSubnet = ones < bits
	}
	return p, nil
}

func (f Factory) Validate(_ context.Context, endpoint models.Endpoint) error {
	validation := errors.NewValidationErrorsBuilder()
	var cfg PluginConfig
	err := json.Unmarshal(endpoint.PluginConfig, &cfg)
	if err != nil {
		validation.Set("plugin_config", "invalid JSON: "+err.Error())
		return validation.Build()
	}

	if cfg.IP == "" {
		validation.Set("plugin_config.ip", "ip is required")
	} else {
		_, err = netlink.ParseAddr(cfg.IP)
		if err != nil {
			validation.Set("plugin_config.ip", "invalid IP address: "+err.Error())
		}
	}

	validationErr := validation.Build()
	if validationErr != nil {
		return validationErr
	}
	return nil
}
