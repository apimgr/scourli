//go:build windows

package email

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"unsafe"

	"golang.org/x/sys/windows"
)

func platformDefaultGateway() (netip.Addr, error) {
	var table *windows.MibIpForwardTable2
	if err := windows.GetIpForwardTable2(windows.AF_UNSPEC, &table); err != nil {
		return netip.Addr{}, err
	}
	if table == nil {
		return netip.Addr{}, errors.New("Windows returned an empty route table")
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	return selectWindowsDefaultGateway(table.Rows())
}

func selectWindowsDefaultGateway(rows []windows.MibIpForwardRow2) (netip.Addr, error) {
	var best netip.Addr
	var bestMetric uint32
	found := false
	for _, row := range rows {
		if row.DestinationPrefix.PrefixLength != 0 || !windowsAddressIsZero(&row.DestinationPrefix.Prefix) {
			continue
		}
		address, err := windowsGatewayAddress(&row.NextHop, row.InterfaceIndex)
		if err != nil || !address.IsValid() || address.IsUnspecified() || address.IsLoopback() {
			continue
		}
		if !found || row.Metric < bestMetric {
			best = address
			bestMetric = row.Metric
			found = true
		}
	}
	if !found {
		return netip.Addr{}, errors.New("no usable Windows default gateway route")
	}
	return best, nil
}

func windowsAddressIsZero(address *windows.RawSockaddrInet) bool {
	switch address.Family {
	case windows.AF_INET:
		value := (*windows.RawSockaddrInet4)(unsafe.Pointer(address))
		return value.Addr == [4]byte{}
	case windows.AF_INET6:
		value := (*windows.RawSockaddrInet6)(unsafe.Pointer(address))
		return value.Addr == [16]byte{}
	default:
		return false
	}
}

func windowsGatewayAddress(address *windows.RawSockaddrInet, interfaceIndex uint32) (netip.Addr, error) {
	switch address.Family {
	case windows.AF_INET:
		value := (*windows.RawSockaddrInet4)(unsafe.Pointer(address))
		return netip.AddrFrom4(value.Addr), nil
	case windows.AF_INET6:
		value := (*windows.RawSockaddrInet6)(unsafe.Pointer(address))
		result := netip.AddrFrom16(value.Addr)
		zone := value.Scope_id
		if zone == 0 && result.IsLinkLocalUnicast() {
			zone = interfaceIndex
		}
		if zone > 0 && result.IsLinkLocalUnicast() {
			iface, err := net.InterfaceByIndex(int(zone))
			if err != nil {
				return netip.Addr{}, fmt.Errorf("resolve gateway interface %d: %w", zone, err)
			}
			result = result.WithZone(iface.Name)
		}
		return result, nil
	default:
		return netip.Addr{}, fmt.Errorf("unsupported gateway address family %d", address.Family)
	}
}
