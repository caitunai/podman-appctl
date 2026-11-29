package config

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const defaultBridge = "br-app"

type hostInterface struct {
	name      string
	up        bool
	physical  bool
	bridge    bool
	addresses []netip.Prefix
}

type ipv4Route struct {
	iface  string
	prefix netip.Prefix
	metric uint64
}

func discoverHostDefaults() hostSettings {
	interfaces, err := net.Interfaces()
	if err != nil {
		return hostSettings{}
	}
	links := make([]hostInterface, 0, len(interfaces))
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		link := hostInterface{name: iface.Name, up: iface.Flags&net.FlagUp != 0}
		sysPath := filepath.Join("/sys/class/net", iface.Name)
		_, deviceErr := os.Stat(filepath.Join(sysPath, "device"))
		link.physical = deviceErr == nil
		_, bridgeErr := os.Stat(filepath.Join(sysPath, "bridge"))
		link.bridge = bridgeErr == nil
		addresses, err := iface.Addrs()
		if err != nil {
			return hostSettings{}
		}
		for _, address := range addresses {
			if network, ok := address.(*net.IPNet); ok {
				ip, validIP := netip.AddrFromSlice(network.IP)
				ip = ip.Unmap()
				prefix, bits := network.Mask.Size()
				if validIP && ip.Is4() && bits == 32 {
					link.addresses = append(link.addresses, netip.PrefixFrom(ip, prefix))
				}
			}
		}
		links = append(links, link)
	}
	routes, err := readIPv4Routes()
	return chooseHostDefaults(links, routes, err == nil)
}

func readIPv4Routes() ([]ipv4Route, error) {
	file, err := os.Open("/proc/net/route")
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return parseIPv4Routes(file, binary.NativeEndian)
}

func parseIPv4Routes(input io.Reader, order binary.ByteOrder) ([]ipv4Route, error) {
	const (
		routeUp     = 0x0001
		routeReject = 0x0200
	)
	scanner := bufio.NewScanner(input)
	if !scanner.Scan() || !strings.HasPrefix(scanner.Text(), "Iface") {
		return nil, errors.New("read IPv4 routes: missing header")
	}
	var routes []ipv4Route
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 8 {
			return nil, errors.New("read IPv4 routes: incomplete row")
		}
		destination, destinationErr := strconv.ParseUint(fields[1], 16, 32)
		flags, flagsErr := strconv.ParseUint(fields[3], 16, 32)
		metric, metricErr := strconv.ParseUint(fields[6], 10, 64)
		mask, maskErr := strconv.ParseUint(fields[7], 16, 32)
		if err := errors.Join(destinationErr, flagsErr, metricErr, maskErr); err != nil {
			return nil, fmt.Errorf("read IPv4 routes: malformed row for %q: %w", fields[0], err)
		}
		var addressBytes, maskBytes [4]byte
		order.PutUint32(addressBytes[:], uint32(destination))
		order.PutUint32(maskBytes[:], uint32(mask))
		length, bits := net.IPMask(maskBytes[:]).Size()
		if bits != 32 {
			return nil, fmt.Errorf("read IPv4 routes: invalid mask for %q", fields[0])
		}
		// Non-default rejected routes can still reserve part of the address space.
		if flags&routeUp != 0 && (length != 0 || flags&routeReject == 0) {
			routes = append(routes, ipv4Route{
				iface:  fields[0],
				prefix: netip.PrefixFrom(netip.AddrFrom4(addressBytes), length).Masked(),
				metric: metric,
			})
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return routes, nil
}

func chooseHostDefaults(links []hostInterface, routes []ipv4Route, routesKnown bool) hostSettings {
	var defaults hostSettings
	lan, lanAddress := selectLAN(links, routes)
	defaults.LANInterface = lan
	if lanAddress.IsValid() {
		defaults.LANAddress = lanAddress.String()
	}
	if !routesKnown {
		return defaults
	}

	for _, link := range links {
		if link.name != defaultBridge {
			continue
		}
		if !link.bridge || len(link.addresses) > 1 {
			return defaults
		}
		if len(link.addresses) == 1 {
			address := link.addresses[0]
			subnet, gateway := address.Masked(), address.Addr()
			if subnet.Bits() <= 30 && gateway.IsGlobalUnicast() && gateway != subnet.Addr() &&
				subnet.Contains(gateway.Next()) && subnetAvailable(subnet, links, routes, defaultBridge) {
				defaults.Subnet = subnet.String()
				defaults.Gateway = gateway.String()
			}
			return defaults
		}
	}
	if !lanAddress.IsValid() {
		return defaults
	}

	first := lanAddress.As4()[3]
	for offset := range 256 {
		octet := byte(int(first) + offset)
		network := netip.AddrFrom4([4]byte{10, 201, octet, 0})
		subnet := netip.PrefixFrom(network, 24)
		if subnetAvailable(subnet, links, routes, "") {
			defaults.Subnet = subnet.String()
			defaults.Gateway = network.Next().String()
			break
		}
	}
	return defaults
}

func selectLAN(links []hostInterface, routes []ipv4Route) (string, netip.Addr) {
	usable := make(map[string][]netip.Addr)
	var physical []string
	for _, link := range links {
		if !link.up || link.name == defaultBridge || !utf8.ValidString(link.name) || strings.ContainsFunc(link.name, unicode.IsControl) {
			continue
		}
		for _, address := range link.addresses {
			if ip := address.Addr(); ip.IsGlobalUnicast() {
				usable[link.name] = append(usable[link.name], ip)
			}
		}
		if link.physical && len(usable[link.name]) != 0 {
			physical = append(physical, link.name)
		}
	}

	var selected string
	var bestMetric uint64
	ambiguous := false
	for _, route := range routes {
		if route.prefix.Bits() != 0 || len(usable[route.iface]) == 0 {
			continue
		}
		switch {
		case selected == "" || route.metric < bestMetric:
			selected, bestMetric, ambiguous = route.iface, route.metric, false
		case route.metric == bestMetric && route.iface != selected:
			ambiguous = true
		}
	}
	if ambiguous {
		return "", netip.Addr{}
	}
	if selected == "" && len(physical) == 1 {
		selected = physical[0]
	}
	if addresses := usable[selected]; len(addresses) == 1 {
		return selected, addresses[0]
	}
	return selected, netip.Addr{}
}

func subnetAvailable(candidate netip.Prefix, links []hostInterface, routes []ipv4Route, existingBridge string) bool {
	for _, link := range links {
		for _, address := range link.addresses {
			network := address.Masked()
			if candidate.Overlaps(network) && (link.name != existingBridge || network != candidate) {
				return false
			}
		}
	}
	for _, route := range routes {
		if route.prefix.Bits() != 0 && candidate.Overlaps(route.prefix) &&
			(route.iface != existingBridge || route.prefix != candidate) {
			return false
		}
	}
	return true
}
