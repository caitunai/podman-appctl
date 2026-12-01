package network

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/netip"
	"slices"
	"strconv"

	"github.com/caitunai/appnet/internal/config"
	"github.com/caitunai/appnet/internal/identity"
)

// ListPods reports Appnet services registered to Podman pods.
func ListPods(ctx context.Context, log io.Writer) (Inventory[ServiceListEntry], error) {
	return listWorkloads(ctx, log, true)
}

// ListServices reports all Appnet service registrations and their network information.
func ListServices(ctx context.Context, log io.Writer) (Inventory[ServiceListEntry], error) {
	return listWorkloads(ctx, log, false)
}

func listWorkloads(ctx context.Context, log io.Writer, podsOnly bool) (Inventory[ServiceListEntry], error) {
	caller, err := identity.PrivilegedUID()
	if err != nil {
		return inventoryFailure[ServiceListEntry]("authorization", err)
	}
	store, err := openStatusStore(registryDirectory, runtimeDirectory)
	if err != nil {
		return inventoryFailure[ServiceListEntry]("registry", err)
	}
	defer store.close()
	names := selectStatusServices(visibleRegistrations(caller, store.entries), StatusFilter{})
	if podsOnly {
		names = slices.DeleteFunc(names, func(service string) bool { return store.entries[service].PodName == "" })
	}
	query := statusQuery{report: newStatusReport(), commands: serviceCommands{log: log}}
	if len(names) == 0 {
		return inventoryResult[ServiceListEntry](query.report, nil)
	}
	networks, configErr := config.LoadNetworks()
	if configErr != nil {
		query.issue("config", "", configErr)
	}
	links, linksKnown := query.inventoryHostLinks(ctx, store, names)
	query.collectServices(ctx, store, names, networks, links, configErr == nil, linksKnown)
	items := make([]ServiceListEntry, 0, len(query.report.Services))
	for _, service := range query.report.Services {
		items = append(items, serviceListEntry(service))
	}
	return inventoryResult(query.report, items)
}

func serviceListEntry(service StatusService) ServiceListEntry {
	item := ServiceListEntry{
		Service: service.Service, Project: service.Project, Kind: service.Workload.Kind, Name: service.Workload.Name,
		Bridge: service.Bridge, State: service.Workload.State, AttachmentState: service.Attachment.State,
		RegisteredIPv4: service.ExpectedIPv4, Domain: service.Hosts.Name, DomainState: service.Hosts.State,
	}
	if service.Attachment.State == "attached" && slices.Contains(service.Attachment.IPv4, service.ExpectedIPv4) {
		item.IPv4 = service.ExpectedIPv4
	}
	return item
}

func (q *statusQuery) inventoryHostLinks(ctx context.Context, store *serviceStore, names []string) ([]link, bool) {
	if !slices.ContainsFunc(names, func(service string) bool {
		_, attached := store.attachments[service]
		return attached
	}) {
		return nil, true
	}
	links, err := q.commands.links(ctx, nil)
	if err != nil {
		q.issue("host_network", "", err)
	}
	return links, err == nil
}

// ListBridges reports configured Appnet bridges, their observed IPv4 addresses and their service domains.
func ListBridges(ctx context.Context, log io.Writer) (Inventory[BridgeListEntry], error) {
	caller, err := identity.PrivilegedUID()
	if err != nil {
		return inventoryFailure[BridgeListEntry]("authorization", err)
	}
	store, storeErr := openStatusStore(registryDirectory, runtimeDirectory)
	if storeErr == nil {
		defer store.close()
	}
	networks, err := config.LoadNetworks()
	if err != nil {
		return inventoryFailure[BridgeListEntry]("config", err)
	}
	query := statusQuery{report: newStatusReport(), commands: serviceCommands{log: log}}
	if len(networks) == 0 {
		return inventoryResult[BridgeListEntry](query.report, nil)
	}
	links, linkErr := inspectInterfaceAddresses(ctx, query.commands.host)
	if linkErr != nil {
		query.issue("host_network", "", linkErr)
	}
	var domains map[string][]string
	if storeErr != nil {
		query.issue("registry", "", storeErr)
	} else {
		managed, err := readManagedServiceHosts()
		if err != nil {
			query.issue("hosts", "", err)
		} else {
			domains = registeredBridgeDomains(networks, visibleRegistrations(caller, store.entries), managed)
		}
	}
	items := make([]BridgeListEntry, 0, len(networks))
	for _, host := range networks {
		item := BridgeListEntry{
			Name: host.Bridge, Default: host.Primary, Subnet: host.Subnet, Gateway: host.Gateway.Addr(),
			State: "unknown", Domains: domains[host.Bridge],
		}
		if linkErr == nil {
			iface, found := findLink(links, host.Bridge)
			switch {
			case !found:
				item.State = "missing"
			case iface.LinkInfo.Kind != "bridge" || iface.Master != "" || iface.Group != strconv.FormatUint(uint64(host.BridgeGroup), 10):
				item.State = "misconfigured"
			default:
				item.State, item.IPv4 = "present", statusIPv4(iface)
			}
		}
		items = append(items, item)
	}
	return inventoryResult(query.report, items)
}

func registeredBridgeDomains(networks config.HostNetworks, entries map[string]Registration, managed map[string][]netip.Addr) map[string][]string {
	domains := make(map[string][]string)
	for service, entry := range entries {
		record := statusHosts(service, entry.IPv4, managed[service], true)
		if record.State != "present" {
			continue
		}
		host, err := networks.Bridge(entry.BridgeName)
		if err == nil && host.Subnet.Contains(entry.IPv4) {
			domains[host.Bridge] = append(domains[host.Bridge], record.Name)
		}
	}
	for names := range maps.Values(domains) {
		slices.Sort(names)
	}
	return domains
}

// ListProjects groups Appnet service registrations by project.
func ListProjects(_ context.Context, _ io.Writer) (Inventory[ProjectListEntry], error) {
	caller, err := identity.PrivilegedUID()
	if err != nil {
		return inventoryFailure[ProjectListEntry]("authorization", err)
	}
	store, err := openStatusStore(registryDirectory, runtimeDirectory)
	if err != nil {
		return inventoryFailure[ProjectListEntry]("registry", err)
	}
	defer store.close()
	projects := make(map[string][]string)
	for name, entry := range visibleRegistrations(caller, store.entries) {
		projects[entry.Project] = append(projects[entry.Project], name)
	}
	items := make([]ProjectListEntry, 0, len(projects))
	for _, name := range slices.Sorted(maps.Keys(projects)) {
		services := projects[name]
		slices.Sort(services)
		items = append(items, ProjectListEntry{Name: name, Services: services})
	}
	return inventoryResult(newStatusReport(), items)
}

func inventoryResult[T any](report StatusReport, items []T) (Inventory[T], error) {
	result := Inventory[T]{Version: report.Version, Complete: report.Complete, Items: items, Issues: report.Issues}
	if !report.Complete {
		return result, errors.New("Appnet inventory query is incomplete")
	}
	return result, nil
}
