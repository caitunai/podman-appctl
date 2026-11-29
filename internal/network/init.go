package network

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/caitunai/appnet/internal/config"
)

const ipv4Forwarding = "net.ipv4.ip_forward"

type link struct {
	Index    int      `json:"ifindex"`
	Peer     int      `json:"link_index"`
	Name     string   `json:"ifname"`
	Group    string   `json:"group"`
	Flags    []string `json:"flags"`
	AltNames []string `json:"altnames"`
	Master   string   `json:"master"`
	LinkInfo struct {
		Kind string `json:"info_kind"`
	} `json:"linkinfo"`
	Addresses []struct {
		Family string     `json:"family"`
		Local  netip.Addr `json:"local"`
		Bits   int        `json:"prefixlen"`
	} `json:"addr_info"`
}

type route struct {
	Destination string `json:"dst"`
	Device      string `json:"dev"`
	Protocol    string `json:"protocol"`
	Type        string `json:"type"`
	Scope       string `json:"scope"`
	Table       string `json:"table"`
}

type hostState struct {
	links      []link
	routes     []route
	forwarding bool
}

type hostReadiness struct {
	bridgeExists bool
	bridgeUp     bool
	gatewaySet   bool
	forwarding   bool
}

// Initialize prepares the configured host network, SNAT, and the applicable DNS listener.
func Initialize(ctx context.Context, log io.Writer) error {
	if runtime.GOOS != "linux" {
		return errors.New("initializing the host network requires Linux")
	}
	if os.Geteuid() != 0 {
		return errors.New("initializing the host network requires root")
	}
	host, err := config.LoadHost()
	if err != nil {
		return err
	}
	run := loggedCommands(log)
	if err := initialize(ctx, host, run); err != nil {
		return err
	}
	if err := initializeSNAT(ctx, host, run); err != nil {
		return fmt.Errorf("configure Appnet IPv4 SNAT: %w", err)
	}
	if err := initializeDNAT(ctx, host, run); err != nil {
		return fmt.Errorf("restore Appnet IPv4 DNAT: %w", err)
	}
	if err := pruneServiceHosts(); err != nil {
		return fmt.Errorf("prune stale Appnet records in /etc/hosts: %w", err)
	}
	usesStub, err := usesResolvedStub("/etc/resolv.conf", "/run/systemd/resolve/stub-resolv.conf")
	if err != nil || !usesStub {
		return err
	}
	if err := initializeResolvedDNS(ctx, host.Gateway.Addr(), "/etc/systemd/resolved.conf.d", run); err != nil {
		return fmt.Errorf("configure systemd-resolved DNS: %w", err)
	}
	return nil
}

func initialize(ctx context.Context, host config.HostNetwork, run commandRunner) error {
	state, err := inspectHost(ctx, run)
	if err != nil {
		return err
	}
	readiness, err := state.assess(host)
	if err != nil {
		return err
	}
	steps := readiness.initializationCommands(host)
	if len(steps) == 0 {
		return nil
	}
	for _, step := range steps {
		if _, err := run(ctx, step[0], step[1:]...); err != nil {
			return err
		}
	}

	if err := check(ctx, host, run); err != nil {
		return fmt.Errorf("verify host network: %w", err)
	}
	return nil
}

func inspectHost(ctx context.Context, run commandRunner) (hostState, error) {
	var state hostState
	links, err := run(ctx, "ip", "-j", "-N", "-d", "address", "show")
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(links, &state.links); err != nil {
		return state, fmt.Errorf("decode interface addresses from ip: %w", err)
	}
	routes, err := run(ctx, "ip", "-j", "-4", "route", "show", "table", "all")
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(routes, &state.routes); err != nil {
		return state, fmt.Errorf("decode IPv4 routes from ip: %w", err)
	}
	forwarding, err := run(ctx, "sysctl", "-n", ipv4Forwarding)
	if err != nil {
		return state, err
	}
	switch value := strings.TrimSpace(string(forwarding)); value {
	case "0":
	case "1":
		state.forwarding = true
	default:
		return state, fmt.Errorf("unexpected %s value %q", ipv4Forwarding, value)
	}
	return state, nil
}

func (state hostState) assess(host config.HostNetwork) (hostReadiness, error) {
	readiness := hostReadiness{forwarding: state.forwarding}
	group := strconv.FormatUint(uint64(host.BridgeGroup), 10)
	var lanReady bool
	for _, iface := range state.links {
		up := slices.Contains(iface.Flags, "UP")
		if iface.Name == host.Bridge {
			if iface.LinkInfo.Kind != "bridge" || iface.Master != "" {
				return hostReadiness{}, fmt.Errorf("interface %q is not a standalone Appnet bridge", host.Bridge)
			}
			if iface.Group != group {
				return hostReadiness{}, fmt.Errorf("interface %q is not a standalone Appnet bridge: group is %q, expected %s", host.Bridge, iface.Group, group)
			}
			readiness.bridgeExists, readiness.bridgeUp = true, up
		} else if slices.Contains(iface.AltNames, host.Bridge) {
			return hostReadiness{}, fmt.Errorf("bridge name %q is already an alternative name of interface %q", host.Bridge, iface.Name)
		}
		for _, address := range iface.Addresses {
			if address.Family != "inet" {
				continue
			}
			prefix := netip.PrefixFrom(address.Local, address.Bits)
			if !address.Local.Is4() || !prefix.IsValid() {
				return hostReadiness{}, fmt.Errorf("invalid IPv4 address reported for interface %q", iface.Name)
			}
			if iface.Name == host.Bridge {
				if prefix != host.Gateway {
					return hostReadiness{}, fmt.Errorf("unexpected IPv4 address %s on Appnet bridge %q, expected %s", prefix, host.Bridge, host.Gateway)
				}
				readiness.gatewaySet = true
				continue
			}
			if host.Subnet.Overlaps(prefix) {
				return hostReadiness{}, fmt.Errorf("container subnet %s overlaps address %s on interface %q", host.Subnet, prefix, iface.Name)
			}
			if iface.Name == host.LANInterface && up && iface.Master != host.Bridge && address.Local == host.LANAddress {
				lanReady = true
			}
		}
	}
	if !lanReady {
		return hostReadiness{}, fmt.Errorf("LAN interface %q must be up with IPv4 address %s and outside the Appnet bridge", host.LANInterface, host.LANAddress)
	}
	var connectedRoute bool
	for _, entry := range state.routes {
		if entry.Destination == "default" {
			continue
		}
		destination := entry.Destination
		if length, found := strings.CutPrefix(destination, "0/"); found {
			destination = "0.0.0.0/" + length
		} else if !strings.Contains(destination, "/") {
			destination += "/32"
		}
		prefix, err := netip.ParsePrefix(destination)
		if err != nil || !prefix.Addr().Is4() {
			return hostReadiness{}, fmt.Errorf("invalid IPv4 route destination %q", entry.Destination)
		}
		if prefix.Bits() == 0 || !host.Subnet.Overlaps(prefix) {
			continue
		}
		if readiness.gatewaySet && entry.Device == host.Bridge && entry.Protocol == "kernel" {
			// Linux installs connected, local and broadcast routes for the gateway address.
			switch entry.Type {
			case "", "unicast":
				if entry.Scope == "link" && prefix == host.Subnet && (entry.Table == "" || entry.Table == "main") {
					connectedRoute = true
					continue
				}
			case "local":
				if prefix == netip.PrefixFrom(host.Gateway.Addr(), 32) {
					continue
				}
			case "broadcast":
				if prefix.Bits() == 32 && host.Subnet.Contains(prefix.Addr()) {
					continue
				}
			}
		}
		return hostReadiness{}, fmt.Errorf("container subnet %s overlaps IPv4 route %s (device %q)", host.Subnet, prefix, entry.Device)
	}
	if readiness.bridgeUp && readiness.gatewaySet && !connectedRoute {
		return hostReadiness{}, fmt.Errorf("missing connected route for %s on Appnet bridge %q", host.Subnet, host.Bridge)
	}
	return readiness, nil
}

func (readiness hostReadiness) initializationCommands(host config.HostNetwork) [][]string {
	var steps [][]string
	if !readiness.bridgeExists {
		// The kernel sets the group atomically when creating the interface.
		steps = append(steps, []string{"ip", "link", "add", "name", host.Bridge, "group", strconv.FormatUint(uint64(host.BridgeGroup), 10), "type", "bridge"})
	}
	if !readiness.gatewaySet {
		steps = append(steps, []string{"ip", "-4", "address", "add", host.Gateway.String(), "broadcast", "+", "dev", host.Bridge})
	}
	if !readiness.bridgeUp {
		steps = append(steps, []string{"ip", "link", "set", "dev", host.Bridge, "up"})
	}
	if !readiness.forwarding {
		steps = append(steps, []string{"sysctl", "-w", ipv4Forwarding + "=1"})
	}
	return steps
}
