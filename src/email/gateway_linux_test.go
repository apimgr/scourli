//go:build linux

package email

import (
	"errors"
	"io"
	"strings"
	"testing"
)

type failedRouteReader struct{}

func (failedRouteReader) Read([]byte) (int, error) {
	return 0, errors.New("route read failed")
}

var _ io.Reader = failedRouteReader{}

func TestParseLinuxIPv4RoutesUsesLowestMetricDefaultGateway(t *testing.T) {
	const routes = `Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT
eth0 00000000 0101A8C0 0003 0 0 100 00000000 0 0 0
eth1 00000000 0100000A 0003 0 0 5 00000000 0 0 0
eth2 00000000 0100000B 0001 0 0 1 00000000 0 0 0
eth3 0100000A 0100000C 0003 0 0 0 00FFFFFF 0 0 0
`
	address, err := parseLinuxIPv4Routes(strings.NewReader(routes))
	if err != nil {
		t.Fatalf("parseLinuxIPv4Routes() error = %v", err)
	}
	if got, want := address.String(), "10.0.0.1"; got != want {
		t.Fatalf("gateway = %q, want %q", got, want)
	}
}

func TestParseLinuxIPv4RoutesNoUsableDefault(t *testing.T) {
	const routes = `Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT
eth0 00000000 00000000 0001 0 0 0 00000000 0 0 0
eth1 malformed 0100000A 0003 0 0 0 00000000 0 0 0
`
	address, err := parseLinuxIPv4Routes(strings.NewReader(routes))
	if err != nil {
		t.Fatalf("parseLinuxIPv4Routes() error = %v", err)
	}
	if address.IsValid() {
		t.Fatalf("gateway = %q, want no address", address)
	}
}

func TestParseLinuxIPv4RoutesReturnsReadErrors(t *testing.T) {
	if _, err := parseLinuxIPv4Routes(failedRouteReader{}); err == nil {
		t.Fatal("parseLinuxIPv4Routes() error = nil, want route read error")
	}
}

func TestParseLinuxIPv6RoutesUsesLowestMetricAndInterfaceZone(t *testing.T) {
	const routes = `00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000001 00000064 00000000 00000000 00000003 eth0
00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000002 00000005 00000000 00000000 00000003 eth1
`
	address, err := parseLinuxIPv6Routes(strings.NewReader(routes))
	if err != nil {
		t.Fatalf("parseLinuxIPv6Routes() error = %v", err)
	}
	if got, want := address.String(), "fe80::2%eth1"; got != want {
		t.Fatalf("gateway = %q, want %q", got, want)
	}
}

func TestParseLinuxIPv6RoutesSkipsNonGatewayRoutes(t *testing.T) {
	const routes = `00000000000000000000000000000000 00 00000000000000000000000000000000 00 00000000000000000000000000000000 00000001 00000000 00000000 00000001 eth0
00000000000000000000000000000000 00 00000000000000000000000000000000 00 fe800000000000000000000000000001 00000001 00000000 00000000 00000001 eth0
`
	address, err := parseLinuxIPv6Routes(strings.NewReader(routes))
	if err != nil {
		t.Fatalf("parseLinuxIPv6Routes() error = %v", err)
	}
	if address.IsValid() {
		t.Fatalf("gateway = %q, want no address", address)
	}
}
