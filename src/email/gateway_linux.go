//go:build linux

package email

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

func platformDefaultGateway() (netip.Addr, error) {
	data, err := os.ReadFile("/proc/net/route")
	if err == nil {
		if address, parseErr := parseLinuxIPv4Routes(bytes.NewReader(data)); parseErr == nil && address.IsValid() {
			return address, nil
		}
	}

	ipv6Data, ipv6Err := os.ReadFile("/proc/net/ipv6_route")
	if ipv6Err == nil {
		if address, parseErr := parseLinuxIPv6Routes(bytes.NewReader(ipv6Data)); parseErr == nil && address.IsValid() {
			return address, nil
		}
	}
	if err != nil && ipv6Err != nil {
		return netip.Addr{}, errors.Join(err, ipv6Err)
	}
	return netip.Addr{}, nil
}

func parseLinuxIPv4Routes(input io.Reader) (netip.Addr, error) {
	scanner := bufio.NewScanner(input)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return netip.Addr{}, err
		}
		return netip.Addr{}, errors.New("empty IPv4 route table")
	}
	var best netip.Addr
	var bestMetric uint64
	found := false
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 8 || fields[1] != "00000000" || fields[7] != "00000000" {
			continue
		}
		flags, err := strconv.ParseUint(fields[3], 16, 32)
		if err != nil || flags&0x3 != 0x3 {
			continue
		}
		gateway, err := strconv.ParseUint(fields[2], 16, 32)
		if err != nil || gateway == 0 {
			continue
		}
		metric, err := strconv.ParseUint(fields[6], 10, 32)
		if err != nil {
			continue
		}
		address := netip.AddrFrom4([4]byte{byte(gateway), byte(gateway >> 8), byte(gateway >> 16), byte(gateway >> 24)})
		if !found || metric < bestMetric {
			best = address
			bestMetric = metric
			found = true
		}
	}
	if err := scanner.Err(); err != nil {
		return netip.Addr{}, err
	}
	if !found {
		return netip.Addr{}, nil
	}
	return best, nil
}

func parseLinuxIPv6Routes(input io.Reader) (netip.Addr, error) {
	scanner := bufio.NewScanner(input)
	var best netip.Addr
	var bestMetric uint64
	found := false
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 10 || fields[0] != strings.Repeat("0", 32) || fields[1] != "00" {
			continue
		}
		gatewayBytes, err := hex.DecodeString(fields[4])
		if err != nil || len(gatewayBytes) != 16 {
			continue
		}
		var raw [16]byte
		copy(raw[:], gatewayBytes)
		address := netip.AddrFrom16(raw)
		if address.IsUnspecified() {
			continue
		}
		flags, err := strconv.ParseUint(fields[8], 16, 32)
		if err != nil || flags&0x3 != 0x3 {
			continue
		}
		metric, err := strconv.ParseUint(fields[5], 16, 32)
		if err != nil {
			continue
		}
		if address.IsLinkLocalUnicast() && fields[9] != "" {
			address = address.WithZone(fields[9])
		}
		if !found || metric < bestMetric {
			best = address
			bestMetric = metric
			found = true
		}
	}
	if err := scanner.Err(); err != nil {
		return netip.Addr{}, err
	}
	if !found {
		return netip.Addr{}, nil
	}
	return best, nil
}
