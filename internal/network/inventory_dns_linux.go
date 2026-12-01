package network

import (
	"cmp"
	"context"
	"io"
	"maps"
	"net/netip"
	"slices"

	"github.com/caitunai/appnet/internal/config"
	"github.com/caitunai/appnet/internal/identity"
)

// ListDNS reports expected and observed Appnet hosts records.
func ListDNS(_ context.Context, log io.Writer) (Inventory[DNSListEntry], error) {
	caller, err := identity.PrivilegedUID()
	if err != nil {
		return inventoryFailure[DNSListEntry]("authorization", err)
	}
	store, err := openStatusStore(registryDirectory, runtimeDirectory)
	if err != nil {
		return inventoryFailure[DNSListEntry]("registry", err)
	}
	defer store.close()
	query := statusQuery{report: newStatusReport(), commands: serviceCommands{log: log}}
	managed, hostsErr := readManagedServiceHosts()
	if hostsErr != nil {
		query.issue("hosts", "", hostsErr)
	}
	var networks config.HostNetworks
	var configErr error
	entries := visibleRegistrations(caller, store.entries)
	if len(entries) != 0 {
		networks, configErr = config.LoadNetworks()
		if configErr != nil {
			query.issue("config", "", configErr)
		}
	}
	if caller != 0 {
		maps.DeleteFunc(managed, func(service string, _ []netip.Addr) bool {
			_, visible := entries[service]
			return !visible
		})
	}
	items := dnsListEntries(entries, managed, hostsErr == nil)
	for i := range items {
		item := &items[i]
		if entry, registered := entries[item.Service]; registered {
			item.Bridge = query.inventoryBridge(item.Service, entry, store.attachments[item.Service], networks, configErr == nil)
		}
	}
	return inventoryResult(query.report, items)
}

func dnsListEntries(entries map[string]Registration, managed map[string][]netip.Addr, hostsKnown bool) []DNSListEntry {
	items := make([]DNSListEntry, 0, len(entries))
	for service, entry := range entries {
		record := statusHosts(service, entry.IPv4, managed[service], hostsKnown)
		if record.Name != "" {
			items = append(items, DNSListEntry{
				Service: service, Domain: record.Name, RegisteredIPv4: entry.IPv4, HostsIPv4: record.IPv4, State: record.State,
			})
		}
	}
	for service, addresses := range managed {
		if _, registered := entries[service]; registered {
			continue
		}
		record := statusHosts(service, netip.Addr{}, addresses, true)
		items = append(items, DNSListEntry{Service: service, Domain: record.Name, HostsIPv4: record.IPv4, State: "orphaned"})
	}
	slices.SortFunc(items, func(a, b DNSListEntry) int { return cmp.Compare(a.Service, b.Service) })
	return items
}
