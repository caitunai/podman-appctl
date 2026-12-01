package network

import (
	"cmp"
	"context"
	"errors"
	"io"
	"maps"
	"net/netip"
	"os"
	"path/filepath"
	"slices"

	"github.com/caitunai/appnet/internal/config"
	"github.com/caitunai/appnet/internal/identity"
)

// ListDNS reports host-wide gateway listeners and caller-visible Appnet hosts records.
func ListDNS(ctx context.Context, log io.Writer) (DNSInventory, error) {
	caller, err := identity.PrivilegedUID()
	if err != nil {
		inventory, err := inventoryFailure[DNSListEntry]("authorization", err)
		return DNSInventory{Inventory: inventory}, err
	}
	query := statusQuery{report: newStatusReport(), commands: serviceCommands{log: log}}
	store, storeErr := openStatusStore(registryDirectory, runtimeDirectory)
	var entries map[string]Registration
	if storeErr != nil {
		query.issue("registry", "", storeErr)
	} else {
		defer store.close()
		entries = visibleRegistrations(caller, store.entries)
	}
	path := filepath.Join(resolvedDirectory, resolvedDropIn)
	gateways, err := readDNSGateways(path)
	if err != nil {
		query.issue("resolved_drop_in", path, err)
	}
	var networks config.HostNetworks
	var configErr error
	if len(gateways) != 0 || len(entries) != 0 {
		networks, configErr = config.LoadNetworks()
		if configErr != nil {
			query.issue("config", "", configErr)
		}
	}
	listeners := query.dnsListeners(ctx, gateways, networks, query.commands.host)
	var items []DNSListEntry
	if storeErr == nil {
		items = query.dnsRecords(caller, store, entries, networks, configErr == nil)
	}
	inventory, err := inventoryResult(query.report, items)
	return DNSInventory{Inventory: inventory, Listeners: listeners}, err
}

func readDNSGateways(path string) ([]netip.Addr, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("Appnet resolved drop-in is not a regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseResolvedGateways(string(data))
}

func (q *statusQuery) dnsListeners(ctx context.Context, gateways []netip.Addr, networks config.HostNetworks, run commandRunner) []DNSListener {
	if len(gateways) == 0 {
		return nil
	}
	bridges := make(map[netip.Addr]string, len(networks))
	for _, host := range networks {
		bridges[host.Gateway.Addr()] = host.Bridge
	}
	sockets, err := resolvedSocketProtocols(ctx, run)
	if err != nil {
		q.issue("resolved_listeners", resolvedUnit, err)
	}
	slices.SortFunc(gateways, netip.Addr.Compare)
	var listeners []DNSListener
	for _, addr := range slices.Compact(gateways) {
		listener := DNSListener{Unit: resolvedUnit, Bridge: bridges[addr], IPv4: addr, Port: 53, State: "unknown"}
		if err == nil {
			listener.State, listener.TCP, listener.UDP = resolvedListenerState(sockets, addr)
		}
		listeners = append(listeners, listener)
	}
	return listeners
}

func (q *statusQuery) dnsRecords(caller uint32, store *serviceStore, entries map[string]Registration, networks config.HostNetworks, configKnown bool) []DNSListEntry {
	managed, hostsErr := readManagedServiceHosts()
	if hostsErr != nil {
		q.issue("hosts", "", hostsErr)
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
			item.Bridge = q.inventoryBridge(item.Service, entry, store.attachments[item.Service], networks, configKnown)
		}
	}
	return items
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
