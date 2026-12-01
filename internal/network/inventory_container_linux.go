package network

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"net/netip"
	"slices"

	"github.com/caitunai/appnet/internal/config"
	"github.com/caitunai/appnet/internal/identity"
)

// ListContainers reports standalone containers and members of registered pods.
func ListContainers(ctx context.Context, log io.Writer, podService string) (Inventory[ContainerListEntry], error) {
	caller, err := identity.PrivilegedUID()
	if err != nil {
		return inventoryFailure[ContainerListEntry]("authorization", err)
	}
	store, err := openStatusStore(registryDirectory, runtimeDirectory)
	if err != nil {
		return inventoryFailure[ContainerListEntry]("registry", err)
	}
	defer store.close()
	entries := visibleRegistrations(caller, store.entries)
	if podService != "" && entries[podService].PodName == "" {
		return inventoryFailure[ContainerListEntry]("filter", fmt.Errorf("service %q is not registered to a pod", podService))
	}
	query := statusQuery{report: newStatusReport(), commands: serviceCommands{log: log}}
	names := selectStatusServices(entries, StatusFilter{Service: podService})
	if len(names) == 0 {
		return inventoryResult[ContainerListEntry](query.report, nil)
	}
	networks, configErr := config.LoadNetworks()
	if configErr != nil {
		query.issue("config", "", configErr)
	}
	managed, hostsErr := readManagedServiceHosts()
	if hostsErr != nil {
		query.issue("hosts", "", hostsErr)
	}
	links, _ := query.inventoryHostLinks(ctx, store, names)
	var items []ContainerListEntry
	for _, name := range names {
		entry, current := store.entries[name], store.attachments[name]
		record := statusHosts(name, entry.IPv4, managed[name], hostsErr == nil)
		base := ContainerListEntry{
			Name: entry.ContainerName, State: "unknown", Service: name, Project: entry.Project, Pod: entry.PodName,
			Bridge: query.inventoryBridge(name, entry, current, networks, configErr == nil),
		}
		if base.Pod == "" {
			base.Domain, base.DomainState = record.Name, record.State
		}
		client, err := newPodmanClient(entry.OwnerUID, log)
		if err != nil {
			query.issue("podman", name, err)
			if base.Pod == "" {
				items = append(items, base)
			}
			continue
		}
		if base.Pod != "" {
			items = append(items, query.listPodContainers(ctx, client, base, record, current, links)...)
			continue
		}
		items = append(items, query.listStandaloneContainer(ctx, client, base, current, links))
	}
	return inventoryResult(query.report, items)
}

func (q *statusQuery) listStandaloneContainer(ctx context.Context, client podmanClient, item ContainerListEntry, current attachment, links []link) ContainerListEntry {
	container, found, err := client.lookup(ctx, item.Name)
	if err != nil {
		q.issue("podman", item.Service, err)
		return item
	}
	if !found {
		item.State = "missing"
		return item
	}
	item.ID, item.State = container.ID, container.State
	if namespace := q.inventoryNamespace(ctx, item, current, container, links); namespace != nil {
		namespace.close()
		item.IPv4 = current.CIDR.Addr()
	}
	return item
}

func (q *statusQuery) listPodContainers(ctx context.Context, client podmanClient, base ContainerListEntry, record StatusHosts, current attachment, links []link) []ContainerListEntry {
	pod, found, err := client.lookupPod(ctx, base.Pod)
	if err != nil {
		q.issue("podman", base.Service, err)
	}
	if err != nil || !found {
		return nil
	}
	var namespace *pinnedNetwork
	var infra inspectedContainer
	if current.PodID == pod.ID && len(links) != 0 {
		infra, err = client.lookupPodInfra(ctx, pod)
		if err != nil {
			q.issue("podman", base.Service, err)
		} else {
			namespace = q.inventoryNamespace(ctx, base, current, infra, links)
			if namespace != nil {
				defer namespace.close()
			}
		}
	}
	items := make([]ContainerListEntry, 0, len(pod.Members))
	for _, member := range pod.Members {
		if member.ID == pod.InfraID {
			continue
		}
		item := base
		item.Name, item.ID, item.State = member.Name, member.ID, member.State
		if namespace != nil && (member.State == "running" || member.State == "paused") {
			shared, err := client.memberSharesNetwork(ctx, pod.ID, member, namespace)
			if err != nil {
				q.issue("pod_member", member.Name, err)
			} else if shared {
				item.IPv4, item.Domain, item.DomainState = current.CIDR.Addr(), record.Name, record.State
			}
		}
		items = append(items, item)
	}
	if namespace != nil {
		if err := namespace.confirm(infra.PID); err != nil {
			q.issue("attachment", base.Service, err)
			for i := range items {
				items[i].IPv4, items[i].Domain, items[i].DomainState = netip.Addr{}, "", ""
			}
		}
	}
	slices.SortFunc(items, func(a, b ContainerListEntry) int { return cmp.Compare(a.Name, b.Name) })
	return items
}

func (q *statusQuery) inventoryNamespace(ctx context.Context, item ContainerListEntry, current attachment, endpoint inspectedContainer, links []link) *pinnedNetwork {
	if current.HostInterface == "" || len(links) == 0 {
		return nil
	}
	state, namespace, err := q.commands.inspectAttachment(ctx, current, endpoint, item.Bridge, links)
	if err != nil {
		q.issue("attachment", item.Service, err)
	}
	if namespace != nil && state.State != "attached" {
		namespace.close()
		return nil
	}
	return namespace
}

func (q *statusQuery) inventoryBridge(name string, entry Registration, current attachment, networks config.HostNetworks, configKnown bool) string {
	if configKnown {
		host, err := networks.Bridge(entry.BridgeName)
		if err == nil {
			return host.Bridge
		}
		q.issue("service_bridge", name, err)
	}
	return cmp.Or(entry.BridgeName, current.Bridge)
}
