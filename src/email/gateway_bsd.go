//go:build darwin || freebsd

package email

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"syscall"

	"golang.org/x/net/route"
)

func platformDefaultGateway() (netip.Addr, error) {
	raw, err := route.FetchRIB(syscall.AF_UNSPEC, route.RIBTypeRoute, 0)
	if err != nil {
		return netip.Addr{}, err
	}
	messages, err := route.ParseRIB(route.RIBTypeRoute, raw)
	if err != nil {
		return netip.Addr{}, err
	}
	return selectBSDDefaultGateway(messages)
}

func selectBSDDefaultGateway(messages []route.Message) (netip.Addr, error) {
	for _, message := range messages {
		entry, ok := message.(*route.RouteMessage)
		if !ok || entry.Flags&syscall.RTF_UP == 0 || entry.Flags&syscall.RTF_GATEWAY == 0 {
			continue
		}
		if entry.Flags&syscall.RTF_REJECT != 0 || entry.Flags&syscall.RTF_BLACKHOLE != 0 {
			continue
		}
		if !bsdDefaultDestination(entry.Addrs) {
			continue
		}
		gateway, err := bsdGatewayAddress(entry)
		if err != nil || !gateway.IsValid() || gateway.IsUnspecified() {
			continue
		}
		return gateway, nil
	}
	return netip.Addr{}, errors.New("no usable BSD default gateway route")
}

func bsdDefaultDestination(addrs []route.Addr) bool {
	if len(addrs) <= syscall.RTAX_DST || addrs[syscall.RTAX_DST] == nil {
		return false
	}
	switch destination := addrs[syscall.RTAX_DST].(type) {
	case *route.Inet4Addr:
		return destination.IP == [4]byte{}
	case *route.Inet6Addr:
		return destination.IP == [16]byte{}
	default:
		return false
	}
}

func bsdGatewayAddress(entry *route.RouteMessage) (netip.Addr, error) {
	if len(entry.Addrs) <= syscall.RTAX_GATEWAY || entry.Addrs[syscall.RTAX_GATEWAY] == nil {
		return netip.Addr{}, errors.New("default route has no gateway address")
	}
	switch gateway := entry.Addrs[syscall.RTAX_GATEWAY].(type) {
	case *route.Inet4Addr:
		return netip.AddrFrom4(gateway.IP), nil
	case *route.Inet6Addr:
		address := netip.AddrFrom16(gateway.IP)
		zoneID := gateway.ZoneID
		if zoneID == 0 && address.IsLinkLocalUnicast() {
			zoneID = entry.Index
		}
		if zoneID > 0 && address.IsLinkLocalUnicast() {
			iface, err := net.InterfaceByIndex(zoneID)
			if err != nil {
				return netip.Addr{}, fmt.Errorf("resolve gateway interface %d: %w", zoneID, err)
			}
			address = address.WithZone(iface.Name)
		}
		return address, nil
	default:
		return netip.Addr{}, fmt.Errorf("unsupported gateway address %T", entry.Addrs[syscall.RTAX_GATEWAY])
	}
}
