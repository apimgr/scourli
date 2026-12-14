//go:build darwin || freebsd

package email

import (
	"net/netip"
	"syscall"
	"testing"

	"golang.org/x/net/route"
)

func TestSelectBSDDefaultGatewaySkipsNonDefaultRoutes(t *testing.T) {
	local := make([]route.Addr, syscall.RTAX_GATEWAY+1)
	local[syscall.RTAX_DST] = &route.Inet4Addr{IP: [4]byte{192, 0, 2, 0}}
	local[syscall.RTAX_GATEWAY] = &route.Inet4Addr{IP: [4]byte{192, 0, 2, 1}}
	defaultRoute := make([]route.Addr, syscall.RTAX_GATEWAY+1)
	defaultRoute[syscall.RTAX_DST] = &route.Inet4Addr{}
	defaultRoute[syscall.RTAX_GATEWAY] = &route.Inet4Addr{IP: [4]byte{192, 0, 2, 254}}
	messages := []route.Message{
		&route.RouteMessage{Flags: syscall.RTF_UP | syscall.RTF_GATEWAY, Addrs: local},
		&route.RouteMessage{Flags: syscall.RTF_UP | syscall.RTF_GATEWAY, Addrs: defaultRoute},
	}

	address, err := selectBSDDefaultGateway(messages)
	if err != nil {
		t.Fatalf("selectBSDDefaultGateway() error = %v", err)
	}
	if want := netip.MustParseAddr("192.0.2.254"); address != want {
		t.Fatalf("gateway = %q, want %q", address, want)
	}
}

func TestSelectBSDDefaultGatewayRejectsDownAndBlackholeRoutes(t *testing.T) {
	addrs := make([]route.Addr, syscall.RTAX_GATEWAY+1)
	addrs[syscall.RTAX_DST] = &route.Inet4Addr{}
	addrs[syscall.RTAX_GATEWAY] = &route.Inet4Addr{IP: [4]byte{192, 0, 2, 1}}
	messages := []route.Message{
		&route.RouteMessage{Flags: syscall.RTF_GATEWAY, Addrs: addrs},
		&route.RouteMessage{Flags: syscall.RTF_UP | syscall.RTF_GATEWAY | syscall.RTF_BLACKHOLE, Addrs: addrs},
	}

	if address, err := selectBSDDefaultGateway(messages); err == nil || address.IsValid() {
		t.Fatalf("selectBSDDefaultGateway() = %q, %v, want no usable route", address, err)
	}
}
