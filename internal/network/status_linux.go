package network

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/caitunai/appnet/internal/config"
	"github.com/caitunai/appnet/internal/identity"
)

// ReadStatus reports live Appnet status without changing its configuration.
func ReadStatus(ctx context.Context, log io.Writer, filter StatusFilter) (StatusReport, error) {
	query := statusQuery{report: newStatusReport(), commands: serviceCommands{log: log}, serviceListeners: true}
	caller, err := identity.PrivilegedUID()
	if err != nil {
		return query.fail("authorization", err)
	}
	if filter.Service != "" && (filter.Project != "" || !serviceName.MatchString(filter.Service)) {
		return query.fail("filter", errors.New("select a valid service or project"))
	}
	if filter.Project != "" && !serviceName.MatchString(filter.Project) {
		return query.fail("filter", fmt.Errorf("invalid project %q", filter.Project))
	}
	query.collect(ctx, filter, caller)
	if !query.report.Complete {
		return query.report, errors.New("status query is incomplete")
	}
	return query.report, nil
}

type statusQuery struct {
	report           StatusReport
	commands         serviceCommands
	serviceListeners bool
}

func (q *statusQuery) fail(component string, err error) (StatusReport, error) {
	q.report.Complete = false
	q.report.Issues = append(q.report.Issues, StatusIssue{Component: component})
	return q.report, err
}

func (q *statusQuery) issue(component, resource string, err error) {
	q.report.Complete = false
	q.report.Issues = append(q.report.Issues, StatusIssue{Component: component, Resource: resource})
	if resource != "" {
		_, _ = fmt.Fprintf(q.commands.log, "status %s for %q: %v\n", component, resource, err)
	} else {
		_, _ = fmt.Fprintf(q.commands.log, "status %s: %v\n", component, err)
	}
}

func (q *statusQuery) collect(ctx context.Context, filter StatusFilter, caller uint32) {
	run := q.commands.host
	store, storeErr := openStatusStore(registryDirectory, runtimeDirectory)
	if storeErr != nil {
		q.issue("registry", "", storeErr)
	} else {
		defer store.close()
	}
	networks, configErr := config.LoadNetworks()
	if configErr != nil {
		q.issue("config", "", configErr)
	}
	state, hostErr := inspectHost(ctx, run)
	if hostErr != nil {
		q.issue("host_network", "", hostErr)
	} else {
		q.report.Host.IPv4Forwarding = &state.forwarding
	}
	listening, err := run(ctx, "ss", "-H", "-lntu")
	if err == nil {
		q.report.Host.Listeners, err = parseStatusSockets(listening)
	}
	if err != nil {
		q.issue("host_listeners", "", err)
	}

	q.collectBridges(ctx, networks, state, hostErr == nil)
	tables := q.inspectStatusNFT(ctx, "ip", "appnet_snat", "appnet_dnat")
	isolation := q.inspectStatusNFT(ctx, "inet", bridgeIsolationTable)
	if configErr == nil {
		state, rules, err := snatStatus(networks, tables["appnet_snat"])
		q.report.Host.SNAT = state
		for index, rule := range rules {
			q.report.Bridges[index].SNAT = rule.State
		}
		if err != nil {
			q.issue("snat_plan", "", err)
		}
		q.report.Host.Isolation = isolation[bridgeIsolationTable].status(bridgeIsolationChains(networks))
	}
	if storeErr != nil {
		return
	}
	services := selectStatusServices(visibleRegistrations(caller, store.entries), filter)
	if len(services) == 0 && (filter.Service != "" || filter.Project != "") {
		q.issue("filter", cmp.Or(filter.Service, filter.Project), errors.New("no registered services matched"))
	}
	q.collectServices(ctx, store, services, networks, state.links, configErr == nil, hostErr == nil)
	if err := store.checkPendingDNAT(); err != nil {
		q.issue("dnat_pending", "", err)
	}
	forwards, err := store.loadForwards()
	if err != nil {
		q.issue("dnat_registry", "", err)
		return
	}
	q.collectDNAT(ctx, store.entries, forwards, services, caller == 0 && filter.Service == "" && filter.Project == "", networks, state, hostErr == nil && configErr == nil, tables["appnet_dnat"])
}

func selectStatusServices(entries map[string]Registration, filter StatusFilter) []string {
	names := make([]string, 0, len(entries))
	for name, entry := range entries {
		if (filter.Service == "" || filter.Service == name) && (filter.Project == "" || filter.Project == entry.Project) {
			names = append(names, name)
		}
	}
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(entries[a].Project, entries[b].Project), cmp.Compare(a, b))
	})
	return names
}

func (q *statusQuery) collectBridges(ctx context.Context, networks config.HostNetworks, state hostState, hostKnown bool) {
	if len(networks) == 0 {
		return
	}
	usesStub, err := usesResolvedStub("/etc/resolv.conf", "/run/systemd/resolve/stub-resolv.conf")
	if !usesStub && err == nil {
		_, err = os.Lstat(filepath.Join(resolvedDirectory, resolvedDropIn))
		usesStub = err == nil
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	}
	var dnsSockets map[string]uint8
	if usesStub && err == nil {
		dnsSockets, err = resolvedSocketProtocols(ctx, q.commands.host)
	}
	dnsKnown := err == nil
	if err != nil {
		q.issue("resolved", "", err)
	}
	for _, host := range networks {
		bridge := StatusBridge{
			Name: host.Bridge, Default: host.Primary, Subnet: host.Subnet, Gateway: host.Gateway.Addr(),
			LANInterface: host.LANInterface, LANAddress: host.LANAddress, State: "unknown", SNAT: "unknown",
			IPv4: []netip.Addr{}, Ports: []string{},
		}
		if hostKnown {
			if iface, present := findLink(state.links, host.Bridge); present {
				bridge.IPv4 = statusIPv4(iface)
			}
			for _, iface := range state.links {
				if iface.Master == host.Bridge {
					bridge.Ports = append(bridge.Ports, iface.Name)
				}
			}
			slices.Sort(bridge.Ports)
			ready, assessErr := state.assess(host)
			switch {
			case assessErr != nil:
				bridge.State = "misconfigured"
				_, _ = fmt.Fprintf(q.commands.log, "status bridge %q: %v\n", host.Bridge, assessErr)
			case !ready.bridgeExists:
				bridge.State = "missing"
			case !ready.bridgeUp:
				bridge.State = "down"
			case !ready.gatewaySet || !ready.forwarding:
				bridge.State = "not_ready"
			default:
				bridge.State = "ready"
			}
		}
		bridge.DNS = q.bridgeStatusDNS(host, dnsKnown, usesStub, dnsSockets)
		q.report.Bridges = append(q.report.Bridges, bridge)
	}
}

func (q *statusQuery) bridgeStatusDNS(host config.HostNetwork, known, expected bool, sockets map[string]uint8) StatusDNS {
	name := "resolv." + host.Bridge + ".conf"
	if host.Primary {
		name = "resolv.conf"
	}
	dns := StatusDNS{State: "unknown", ResolverFile: filepath.Join(filepath.Dir(config.DefaultPath), name)}
	if info, err := os.Stat(dns.ResolverFile); err == nil || errors.Is(err, os.ErrNotExist) {
		dns.ResolverExists = new(err == nil && info.Mode().IsRegular())
	} else {
		q.issue("resolver_file", host.Bridge, err)
	}
	if known {
		if !expected {
			dns.State = "not_configured"
			return dns
		}
		protocols := sockets[net.JoinHostPort(host.Gateway.Addr().String(), "53")]
		dns.TCP, dns.UDP = new(protocols&resolvedTCP != 0), new(protocols&resolvedUDP != 0)
		dns.State = "not_ready"
		if *dns.TCP && *dns.UDP {
			dns.State = "ready"
		}
	}
	return dns
}

func parseStatusSockets(data []byte) (StatusSockets, error) {
	result := newStatusSockets("available")
	unique := make(map[StatusSocket]struct{})
	for line := range strings.Lines(string(data)) {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) < 6 || (fields[0] != "tcp" && fields[0] != "udp") {
			return newStatusSockets("unknown"), errors.New("unexpected TCP/UDP socket listing")
		}
		endpoint := fields[4]
		delimiter := strings.LastIndexByte(endpoint, ':')
		if delimiter <= 0 {
			return newStatusSockets("unknown"), fmt.Errorf("invalid socket endpoint %q", endpoint)
		}
		port, err := strconv.ParseUint(endpoint[delimiter+1:], 10, 16)
		if err != nil || port == 0 {
			return newStatusSockets("unknown"), fmt.Errorf("invalid port in socket endpoint %q", endpoint)
		}
		address := strings.TrimPrefix(strings.TrimSuffix(endpoint[:delimiter], "]"), "[")
		unique[StatusSocket{Protocol: fields[0], Address: address, Port: uint16(port)}] = struct{}{}
	}
	if len(unique) != 0 {
		result.Items = slices.SortedFunc(maps.Keys(unique), func(a, b StatusSocket) int {
			return cmp.Or(cmp.Compare(a.Protocol, b.Protocol), cmp.Compare(a.Port, b.Port), cmp.Compare(a.Address, b.Address))
		})
	}
	return result, nil
}

func statusIPv4(iface link) []netip.Addr {
	addresses := []netip.Addr{}
	for _, entry := range iface.Addresses {
		if entry.Family == "inet" && entry.Local.Is4() {
			addresses = append(addresses, entry.Local)
		}
	}
	slices.SortFunc(addresses, netip.Addr.Compare)
	return slices.Compact(addresses)
}
