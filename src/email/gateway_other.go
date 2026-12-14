//go:build !linux && !darwin && !freebsd && !windows

package email

import (
	"errors"
	"net/netip"
)

func platformDefaultGateway() (netip.Addr, error) {
	return netip.Addr{}, errors.New("default gateway lookup is unsupported on this platform")
}
