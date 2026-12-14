//go:build windows

package email

import (
	"net/netip"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
)

func TestSelectWindowsDefaultGatewayChoosesLowestMetric(t *testing.T) {
	rows := []windows.MibIpForwardRow2{
		windowsDefaultRoute([4]byte{192, 0, 2, 1}, 100),
		windowsDefaultRoute([4]byte{192, 0, 2, 254}, 10),
		windowsDefaultRoute([4]byte{192, 0, 2, 2}, 1),
	}
	rows[2].DestinationPrefix.PrefixLength = 24

	address, err := selectWindowsDefaultGateway(rows)
	if err != nil {
		t.Fatalf("selectWindowsDefaultGateway() error = %v", err)
	}
	if want := netip.MustParseAddr("192.0.2.254"); address != want {
		t.Fatalf("gateway = %q, want %q", address, want)
	}
}

func TestSelectWindowsDefaultGatewayRejectsZeroAndUnsupportedRoutes(t *testing.T) {
	zero := windowsDefaultRoute([4]byte{}, 1)
	unsupported := windowsDefaultRoute([4]byte{192, 0, 2, 1}, 1)
	unsupported.NextHop.Family = windows.AF_UNSPEC
	if address, err := selectWindowsDefaultGateway([]windows.MibIpForwardRow2{zero, unsupported}); err == nil || address.IsValid() {
		t.Fatalf("selectWindowsDefaultGateway() = %q, %v, want no usable route", address, err)
	}
}

func windowsDefaultRoute(gateway [4]byte, metric uint32) windows.MibIpForwardRow2 {
	var row windows.MibIpForwardRow2
	row.Metric = metric
	row.DestinationPrefix.Prefix.Family = windows.AF_INET
	nextHop := (*windows.RawSockaddrInet4)(unsafe.Pointer(&row.NextHop))
	nextHop.Family = windows.AF_INET
	nextHop.Addr = gateway
	return row
}
