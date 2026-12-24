package network

import (
	"context"
	"net"
	"syscall"
	"time"

	"github.com/vishvananda/netlink"

	"github.com/Scalingo/go-utils/errors/v3"
	"github.com/Scalingo/go-utils/retry"
)

type Interface interface {
	ListIPs(ctx context.Context) ([]netlink.Addr, error)
	EnsureIP(ctx context.Context, ip string) error
	RemoveIP(ctx context.Context, ip string) error
}

type addressHandle interface {
	AddrList(link netlink.Link, family int) ([]netlink.Addr, error)
	AddrAdd(link netlink.Link, addr *netlink.Addr) error
	AddrDel(link netlink.Link, addr *netlink.Addr) error
}

type NetInterface struct {
	card   *net.Interface
	link   netlink.Link
	arp    ARP
	handle addressHandle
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
		card:   card,
		link:   link,
		arp:    GetArp(),
		handle: &netlink.Handle{},
	}, nil
}

// Retry only idempotent operations. Netlink's ErrDumpInterrupted matches EINTR.
func retryNetlink(ctx context.Context, operation func() error) error {
	retryer := retry.New(retry.WithMaxAttempts(3), retry.WithWaitDuration(10*time.Millisecond))
	return retryer.Do(ctx, func(_ context.Context) error {
		err := operation()
		if err == nil || errors.Is(err, syscall.EINTR) || errors.Is(err, syscall.ENOBUFS) {
			return err
		}
		// Netlink also returns EAGAIN for a socket timeout. Don't repeat that wait.
		return retry.NewRetryCancelError(err)
	})
}

func (i NetInterface) ListIPs(ctx context.Context) ([]netlink.Addr, error) {
	var addrs []netlink.Addr
	err := retryNetlink(ctx, func() error {
		var err error
		addrs, err = i.handle.AddrList(i.link, netlink.FAMILY_ALL)
		return err
	})
	if err != nil {
		return nil, errors.Wrap(ctx, err, "list interface IPs")
	}
	return addrs, nil
}

func (i NetInterface) hasIP(ctx context.Context, addr *netlink.Addr) (bool, error) {
	addrs, err := i.ListIPs(ctx)
	if err != nil {
		return false, err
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
	err := i.handle.AddrAdd(i.link, addr)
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

	// Delete directly so an interrupted address dump cannot prevent cleanup.
	err = retryNetlink(ctx, func() error {
		return i.handle.AddrDel(i.link, addr)
	})
	if err != nil && !errors.Is(err, syscall.EADDRNOTAVAIL) {
		return errors.Wrap(ctx, err, "remove address from network interface")
	}

	return nil
}
