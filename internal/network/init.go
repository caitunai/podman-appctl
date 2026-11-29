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
	"strings"

	"github.com/caitunai/appnet/internal/config"
)

const (
	// The kernel sets the interface group atomically when creating the bridge.
	bridgeGroup    = "1095782478" // 0x4150504E (APPN)
	ipv4Forwarding = "net.ipv4.ip_forward"
)

type commandRunner func(context.Context, string, ...string) ([]byte, error)

type link struct {
	Name     string   `json:"ifname"`
	Group    string   `json:"group"`
	Flags    []string `json:"flags"`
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

// Initialize creates or completes the configured host network and verifies its state.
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
	return initialize(ctx, host, func(ctx context.Context, name string, args ...string) ([]byte, error) {
		return runCommand(ctx, log, name, args...)
	})
}

func initialize(ctx context.Context, host config.HostNetwork, run commandRunner) error {
	state, err := inspectHost(ctx, run)
	if err != nil {
		return err
	}
	steps, err := state.plan(host)
	if err != nil || len(steps) == 0 {
		return err
	}
	for _, step := range steps {
		if _, err := run(ctx, step[0], step[1:]...); err != nil {
			return err
		}
	}

	state, err = inspectHost(ctx, run)
	if err != nil {
		return fmt.Errorf("verify host network: %w", err)
	}
	pending, err := state.plan(host)
	if err != nil {
		return fmt.Errorf("verify host network: %w", err)
	}
	if len(pending) != 0 {
		return fmt.Errorf("verify host network: %s is still required", strings.Join(pending[0], " "))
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

func (state hostState) plan(host config.HostNetwork) ([][]string, error) {
	var bridgeExists, bridgeUp, gatewaySet, lanReady bool
	for _, iface := range state.links {
		up := slices.Contains(iface.Flags, "UP")
		if iface.Name == host.Bridge {
			if iface.LinkInfo.Kind != "bridge" || iface.Group != bridgeGroup || iface.Master != "" {
				return nil, fmt.Errorf("interface %q is not a standalone Appnet bridge", host.Bridge)
			}
			bridgeExists, bridgeUp = true, up
		}
		for _, address := range iface.Addresses {
			if address.Family != "inet" {
				continue
			}
			prefix := netip.PrefixFrom(address.Local, address.Bits)
			if !address.Local.Is4() || !prefix.IsValid() {
				return nil, fmt.Errorf("invalid IPv4 address reported for interface %q", iface.Name)
			}
			if iface.Name == host.Bridge {
				if prefix != host.Gateway {
					return nil, fmt.Errorf("unexpected IPv4 address %s on Appnet bridge %q, expected %s", prefix, host.Bridge, host.Gateway)
				}
				gatewaySet = true
				continue
			}
			if host.Subnet.Overlaps(prefix) {
				return nil, fmt.Errorf("container subnet %s overlaps address %s on interface %q", host.Subnet, prefix, iface.Name)
			}
			if iface.Name == host.LANInterface && up && iface.Master != host.Bridge && address.Local == host.LANAddress {
				lanReady = true
			}
		}
	}
	if !lanReady {
		return nil, fmt.Errorf("LAN interface %q must be up with IPv4 address %s and outside the Appnet bridge", host.LANInterface, host.LANAddress)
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
			return nil, fmt.Errorf("invalid IPv4 route destination %q", entry.Destination)
		}
		if prefix.Bits() == 0 || !host.Subnet.Overlaps(prefix) {
			continue
		}
		if gatewaySet && entry.Device == host.Bridge && entry.Protocol == "kernel" {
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
		return nil, fmt.Errorf("container subnet %s overlaps IPv4 route %s (device %q)", host.Subnet, prefix, entry.Device)
	}
	if bridgeUp && gatewaySet && !connectedRoute {
		return nil, fmt.Errorf("missing connected route for %s on Appnet bridge %q", host.Subnet, host.Bridge)
	}

	var steps [][]string
	if !bridgeExists {
		steps = append(steps, []string{"ip", "link", "add", "name", host.Bridge, "group", bridgeGroup, "type", "bridge"})
	}
	if !gatewaySet {
		steps = append(steps, []string{"ip", "-4", "address", "add", host.Gateway.String(), "broadcast", "+", "dev", host.Bridge})
	}
	if !bridgeUp {
		steps = append(steps, []string{"ip", "link", "set", "dev", host.Bridge, "up"})
	}
	if !state.forwarding {
		steps = append(steps, []string{"sysctl", "-w", ipv4Forwarding + "=1"})
	}
	return steps, nil
}
