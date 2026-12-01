package network

import (
	"cmp"
	"context"
	"io"
	"maps"
	"slices"

	"github.com/caitunai/appnet/internal/identity"
)

// ListVeths reports the state of recorded Appnet veths.
func ListVeths(ctx context.Context, log io.Writer) (Inventory[VethListEntry], error) {
	caller, err := identity.PrivilegedUID()
	if err != nil {
		return inventoryFailure[VethListEntry]("authorization", err)
	}
	store, err := openStatusStore(registryDirectory, runtimeDirectory)
	if err != nil {
		return inventoryFailure[VethListEntry]("registry", err)
	}
	defer store.close()
	query := statusQuery{report: newStatusReport(), commands: serviceCommands{log: log}}
	if len(store.attachments) == 0 {
		return inventoryResult[VethListEntry](query.report, nil)
	}
	links, linkErr := query.commands.links(ctx, nil)
	if linkErr != nil {
		query.issue("host_network", "", linkErr)
	}
	names := slices.SortedFunc(maps.Keys(store.attachments), func(a, b string) int {
		return cmp.Or(cmp.Compare(store.attachments[a].Bridge, store.attachments[b].Bridge), cmp.Compare(a, b))
	})
	items := make([]VethListEntry, 0, len(names))
	for _, name := range names {
		current := store.attachments[name]
		if caller != 0 && current.Registration.OwnerUID != caller {
			continue
		}
		item := VethListEntry{
			Service: name, Project: current.Registration.Project, Bridge: current.Bridge, HostInterface: current.HostInterface,
			ContainerInterface: containerInterface, RegisteredIPv4: current.CIDR.Addr(), State: "unknown",
		}
		if linkErr == nil {
			item = query.observeVeth(ctx, item, current, links)
		}
		items = append(items, item)
	}
	return inventoryResult(query.report, items)
}

func (q *statusQuery) observeVeth(ctx context.Context, item VethListEntry, current attachment, links []link) VethListEntry {
	if _, found := findLink(links, current.HostInterface); !found {
		item.State = "missing"
		return item
	}
	_, endpoint, err := q.statusWorkload(ctx, current.Registration, true)
	if err != nil {
		q.issue("podman", item.Service, err)
		return item
	}
	state, namespace, err := q.commands.inspectAttachment(ctx, current, endpoint, current.Bridge, links)
	if err != nil {
		q.issue("attachment", item.Service, err)
		return item
	}
	if namespace != nil {
		namespace.close()
	}
	item.State = state.State
	if item.State == "attached" {
		item.IPv4 = item.RegisteredIPv4
	}
	return item
}
