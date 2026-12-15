package network

import (
	"context"
	"net"

	"github.com/vishvananda/netlink"

	"github.com/Scalingo/go-utils/errors/v3"
)

type Interface interface {
	EnsureIP(ctx context.Context, ip string) error
	RemoveIP(ctx context.Context, ip string) error
}

type NetInterface struct {
	card *net.Interface
	link netlink.Link
	arp  ARP
}

func NewNetworkInterfaceFromName(ctx context.Context, name string) (NetInterface, error) {
	link, err := netlink.LinkByName(name)
	if err != nil {
		return NetInterface{}, errors.Wrap(ctx, err, "open network interface")
	}

	card, err := net.InterfaceByName(name)
	if err != nil {
		return NetInterface{}, errors.Wrap(ctx, err, "find network interface")
	}

	return NetInterface{
		card: card,
		link: link,
		arp:  GetArp(),
	}, nil
}

func (i NetInterface) hasIP(ctx context.Context, addr *netlink.Addr) (bool, error) {
	addrs, err := netlink.AddrList(i.link, netlink.FAMILY_ALL)
	if err != nil {
		return false, errors.Wrap(ctx, err, "list interface IPs")
	}

	for _, a := range addrs {
		if a.IP.Equal(addr.IP) {
			return true, nil
		}
	}
	return false, nil
}

func (i NetInterface) EnsureIP(ctx context.Context, ip string) error {
	addr, err := netlink.ParseAddr(ip)
	if err != nil {
		return errors.Wrap(ctx, err, "parse IP address")
	}

	has, err := i.hasIP(ctx, addr)
	if err != nil {
		return errors.Wrap(ctx, err, "check whether IP is present")
	}

	// If the IP has not been configured on the interface
	if !has {
		// Add it
		err := i.addIP(ctx, addr)
		if err != nil {
			return errors.Wrap(ctx, err, "add IP address")
		}
	}
	// Send the gratuitous ARP request (it wont hurt anyone)
	err = i.arp.GratuitousArp(GratuitousArpRequest{
		IP:        addr.IP,
		Interface: i.card,
	})
	if err != nil {
		return errors.Wrap(ctx, err, "send gratuitous ARP")
	}
	return nil
}

func (i NetInterface) addIP(ctx context.Context, addr *netlink.Addr) error {
	err := netlink.AddrAdd(i.link, addr)
	if err != nil {
		return errors.Wrap(ctx, err, "add address to network interface")
	}

	return nil
}

func (i NetInterface) RemoveIP(ctx context.Context, ip string) error {
	addr, err := netlink.ParseAddr(ip)
	if err != nil {
		return errors.Wrap(ctx, err, "parse IP address")
	}

	has, err := i.hasIP(ctx, addr)
	if err != nil {
		return errors.Wrap(ctx, err, "check whether IP is present before removal")
	}

	if !has {
		return nil
	}

	err = netlink.AddrDel(i.link, addr)
	if err != nil {
		return errors.Wrap(ctx, err, "remove address from network interface")
	}

	return nil
}
