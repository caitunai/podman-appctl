package network

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"

	"github.com/caitunai/appnet/internal/config"
)

type statusNFTTable struct {
	known   bool
	present bool
	header  string
	listing string
	chains  map[string]map[string]bool
}

func (q *statusQuery) inspectStatusNFT(ctx context.Context, family string, names ...string) map[string]statusNFTTable {
	result := make(map[string]statusNFTTable)
	inventory, err := nftTables(ctx, q.commands.host, family)
	if err != nil {
		q.issue("nft_inventory", family, err)
		return result
	}
	for _, name := range names {
		table := statusNFTTable{known: true, header: "table " + family + " " + name + " { " + appnetNATComment + " "}
		if slices.ContainsFunc(inventory, func(entry nftTable) bool { return entry.Name == name }) {
			output, err := q.commands.host(ctx, "nft", "-n", "-s", "-y", "list", "table", family, name)
			if err != nil {
				q.issue("nft_table", name, err)
				continue
			}
			table.present, table.listing = true, compactNATTable(output)
			table.chains = statusNFTChains(output)
		}
		result[name] = table
	}
	return result
}

func statusNFTChains(data []byte) map[string]map[string]bool {
	chains := make(map[string]map[string]bool)
	var chain map[string]bool
	for line := range strings.Lines(string(data)) {
		line := compactNATTable([]byte(line))
		if name, ok := strings.CutPrefix(line, "chain "); ok && strings.HasSuffix(name, " {") {
			chain = make(map[string]bool)
			chains[strings.TrimSuffix(name, " {")] = chain
		} else if line == "}" {
			chain = nil
		} else if chain != nil && line != "" {
			chain[line] = true
		}
	}
	return chains
}

func (table statusNFTTable) availability(expected []nftChain) string {
	switch {
	case !table.known:
		return "unknown"
	case !table.present && len(expected) == 0:
		return "not_configured"
	case !table.present:
		return "missing"
	case !strings.HasPrefix(table.listing, table.header):
		return "unmanaged"
	case len(expected) == 0:
		return "drifted"
	default:
		return ""
	}
}

func (table statusNFTTable) status(expected []nftChain) string {
	if state := table.availability(expected); state != "" {
		return state
	}
	if table.listing == expectedNFTTable(table.header, expected) {
		return "ready"
	}
	return "drifted"
}

func (table statusNFTTable) ruleStatus(expected []nftChain) string {
	if state := table.availability(expected); state != "" {
		return state
	}
	for _, chain := range expected {
		current := table.chains[chain.name]
		if !current[chain.definition()] {
			return "drifted"
		}
		for _, rule := range chain.rules {
			if !current[rule.listing] {
				return "drifted"
			}
		}
	}
	return "installed"
}

func snatStatus(networks config.HostNetworks, table statusNFTTable) (string, []SNATEntry, error) {
	chains, err := snatChains(networks)
	state := "unknown"
	if err == nil {
		state = table.status(chains)
	}
	entries := make([]SNATEntry, 0, len(networks))
	for index, host := range networks {
		entry := SNATEntry{Bridge: host.Bridge, Subnet: host.Subnet, LANInterface: host.LANInterface, LANAddress: host.LANAddress, State: "unknown"}
		if err == nil {
			chain := chains[0]
			chain.rules = chain.rules[index : index+1]
			entry.State = table.ruleStatus([]nftChain{chain})
		}
		entries = append(entries, entry)
	}
	return state, entries, err
}

func (q *statusQuery) collectDNAT(ctx context.Context, entries map[string]Registration, forwards map[forwardPort]DNATForward, services []string, all bool, networks config.HostNetworks, state hostState, hostKnown bool, table statusNFTTable) {
	if len(forwards) == 0 {
		q.report.Host.DNAT = table.status(nil)
		return
	}
	var physical []dnatInterface
	var active map[string]net.Interface
	var activeErr error
	if hostKnown {
		var err error
		physical, err = physicalInterfaces()
		if err == nil {
			active, activeErr = activeDNATBridges(state, networks)
			if activeErr != nil {
				q.issue("dnat_plan", "", activeErr)
			}
		}
		if err != nil {
			q.issue("dnat_plan", "", err)
			hostKnown = false
		}
	}
	if hostKnown && activeErr == nil {
		plan, err := buildDNAT(networks, active, entries, forwards, physical)
		if err != nil {
			q.issue("dnat_plan", "", err)
		} else {
			q.report.Host.DNAT = table.status(plan.chains)
		}
	}
	ports := slices.SortedFunc(maps.Keys(forwards), func(a, b forwardPort) int {
		return cmp.Or(cmp.Compare(a.protocol, b.protocol), cmp.Compare(a.port, b.port))
	})
	localnet := make(map[string]*bool)
	listeners := make(map[string]StatusSockets, len(q.report.Services))
	for _, service := range q.report.Services {
		listeners[service.Service] = service.Listeners
	}
	for _, key := range ports {
		forward := forwards[key]
		if !all && !slices.Contains(services, forward.Service) {
			continue
		}
		entry := entries[forward.Service]
		mapping := StatusDNAT{
			DNATEntry: DNATEntry{
				Service: forward.Service, Protocol: forward.Protocol, HostPort: forward.HostPort, ContainerPort: forward.ContainerPort,
				ExcludeInterfaces: append([]string{}, forward.ExcludeInterfaces...), TargetIPv4: entry.IPv4, State: "unknown",
			},
			TargetListener: statusTargetListener(forward, entry.IPv4, listeners[forward.Service]),
		}
		if hostKnown {
			plan, err := buildDNAT(networks, active, entries, map[forwardPort]DNATForward{key: forward}, physical)
			switch {
			case err != nil:
				q.issue("dnat_mapping", key.String(), err)
			case len(plan.chains) == 0:
				mapping.State = "bridge_not_ready"
			default:
				mapping.State = table.ruleStatus(plan.chains)
				bridge := plan.bridges[0].Name
				if _, checked := localnet[bridge]; !checked {
					localnet[bridge] = q.statusLocalnet(ctx, bridge)
				}
				mapping.RouteLocalnet = localnet[bridge]
			}
		}
		q.report.DNAT = append(q.report.DNAT, mapping)
	}
}

func statusTargetListener(forward DNATForward, target netip.Addr, sockets StatusSockets) string {
	if sockets.State == "not_applicable" {
		return "not_applicable"
	}
	if sockets.State != "available" || !target.Is4() {
		return "unknown"
	}
	state := "not_listening"
	for _, socket := range sockets.Items {
		if socket.Protocol != forward.Protocol || socket.Port != forward.ContainerPort {
			continue
		}
		switch socket.Address {
		case "0.0.0.0", target.String():
			return "listening"
		case "::", "*":
			// The socket listing does not say whether an IPv6 wildcard accepts IPv4.
			state = "unknown"
		default:
			if address, err := netip.ParseAddr(socket.Address); err == nil && address.Unmap() == target {
				return "listening"
			}
		}
	}
	return state
}

func (q *statusQuery) statusLocalnet(ctx context.Context, bridge string) *bool {
	key := routeLocalnetKey(bridge)
	output, err := q.commands.host(ctx, "sysctl", "-n", key)
	if err == nil {
		value := strings.TrimSpace(string(output))
		if value == "0" || value == "1" {
			return new(value == "1")
		}
		err = fmt.Errorf("unexpected %s value %q", key, value)
	}
	q.issue("route_localnet", bridge, err)
	return nil
}
