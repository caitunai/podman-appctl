package network

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/caitunai/appnet/internal/config"
)

func (q *statusQuery) collectServices(ctx context.Context, store *serviceStore, names []string, networks config.HostNetworks, links []link, configKnown, hostKnown bool) {
	if len(names) == 0 {
		return
	}
	managed, hostsErr := readManagedServiceHosts()
	if hostsErr != nil {
		q.issue("hosts", "", hostsErr)
	}
	for _, name := range names {
		entry := store.entries[name]
		current, recorded := store.attachments[name]
		service := StatusService{
			Service: name, Project: entry.Project, OwnerUID: entry.OwnerUID, Bridge: entry.BridgeName, ExpectedIPv4: entry.IPv4,
			Attachment: StatusAttachment{State: "unknown", IPv4: []netip.Addr{}}, Listeners: newStatusSockets("unknown"),
			Hosts: statusHosts(name, entry.IPv4, managed[name], hostsErr == nil),
		}
		if configKnown {
			host, err := networks.Bridge(entry.BridgeName)
			if err != nil {
				q.issue("service_bridge", name, err)
			} else {
				service.Bridge = host.Bridge
			}
		}
		if !recorded {
			service.Attachment.State = "detached"
			service.Listeners.State = "not_applicable"
		} else {
			service.Attachment.HostInterface = current.HostInterface
			service.Attachment.ContainerInterface = containerInterface
		}
		workload, endpoint, err := q.statusWorkload(ctx, entry, recorded)
		service.Workload = workload
		if err != nil {
			q.issue("podman", name, err)
		} else if recorded && hostKnown {
			q.collectAttachment(ctx, &service, endpoint, current, links)
		}
		q.report.Services = append(q.report.Services, service)
	}
}

func readManagedServiceHosts() (map[string][]netip.Addr, error) {
	hosts, err := os.ReadFile("/etc/hosts")
	if err != nil {
		return nil, err
	}
	managed := make(map[string][]netip.Addr)
	for line := range strings.Lines(string(hosts)) {
		if name, addr := managedServiceHost(line); name != "" {
			managed[name] = append(managed[name], addr)
		}
	}
	return managed, nil
}

func statusHosts(service string, target netip.Addr, addresses []netip.Addr, known bool) StatusHosts {
	entry := StatusHosts{State: "not_applicable", IPv4: []netip.Addr{}}
	if !validServiceDNSName(service) {
		return entry
	}
	entry.Name = service + serviceDNSSuffix
	entry.State = "unknown"
	if known {
		switch {
		case len(addresses) == 0:
			entry.State = "missing"
		case len(addresses) == 1 && addresses[0] == target:
			entry.State = "present"
		default:
			entry.State = "mismatch"
		}
		entry.IPv4 = append(entry.IPv4, addresses...)
		slices.SortFunc(entry.IPv4, netip.Addr.Compare)
	}
	return entry
}

func (q *statusQuery) statusWorkload(ctx context.Context, entry Registration, recorded bool) (StatusWorkload, inspectedContainer, error) {
	workload := StatusWorkload{Kind: "container", Name: entry.ContainerName, State: "unknown"}
	if entry.PodName != "" {
		workload.Kind, workload.Name = "pod", entry.PodName
	}
	client, err := newPodmanClient(entry.OwnerUID, q.commands.log)
	if err != nil {
		return workload, inspectedContainer{}, err
	}
	if entry.PodName == "" {
		container, found, err := client.lookup(ctx, entry.ContainerName)
		if err == nil && !found {
			workload.State = "missing"
		} else if err == nil {
			workload.ID, workload.State = container.ID, container.State
		}
		return workload, container, err
	}
	pod, found, err := client.lookupPod(ctx, entry.PodName)
	if err != nil {
		return workload, inspectedContainer{}, err
	}
	if !found {
		workload.State = "missing"
		return workload, inspectedContainer{}, nil
	}
	workload.ID, workload.State, workload.InfraID = pod.ID, pod.State, pod.InfraID
	for _, member := range pod.Members {
		workload.Members = append(workload.Members, StatusMember{ID: member.ID, State: member.State})
	}
	slices.SortFunc(workload.Members, func(a, b StatusMember) int { return strings.Compare(a.ID, b.ID) })
	if !recorded {
		return workload, inspectedContainer{}, nil
	}
	infra, err := client.lookupPodInfra(ctx, pod)
	return workload, infra, err
}

func (q *statusQuery) collectAttachment(ctx context.Context, service *StatusService, endpoint inspectedContainer, current attachment, links []link) {
	state, namespace, err := q.commands.inspectAttachment(ctx, current, endpoint, service.Bridge, links)
	service.Attachment = state
	if err != nil {
		q.issue("attachment", service.Service, err)
		return
	}
	if namespace == nil {
		service.Listeners.State = "not_applicable"
		return
	}
	defer namespace.close()
	if !q.serviceListeners {
		return
	}
	output, err := q.commands.withNetwork(ctx, namespace, true, "ss", "-H", "-lntu")
	if err == nil {
		err = namespace.confirm(endpoint.PID)
	}
	if err == nil {
		service.Listeners, err = parseStatusSockets(output)
	}
	if err != nil {
		q.issue("service_listeners", service.Service, err)
	}
}

// inspectAttachment returns a pinned namespace only when its veth and registered address are verified.
func (commands serviceCommands) inspectAttachment(ctx context.Context, current attachment, endpoint inspectedContainer, bridge string, links []link) (_ StatusAttachment, verified *pinnedNetwork, _ error) {
	state := StatusAttachment{
		State: "unknown", IPv4: []netip.Addr{},
		HostInterface: current.HostInterface, ContainerInterface: containerInterface,
	}
	host, found := findLink(links, current.HostInterface)
	if !found || host.LinkInfo.Kind != "veth" || host.Group != strconv.FormatUint(uint64(current.VethGroup), 10) || host.Master != current.Bridge ||
		bridge != "" && bridge != current.Bridge || endpoint.ID != current.ContainerID || endpoint.PID <= 0 || endpoint.Mode != "none" || current.PodID != "" && endpoint.PodID != current.PodID {
		state.State = "stale"
		return state, nil, nil
	}
	namespace, err := pinContainerNetwork(endpoint.PID, current.Registration.OwnerUID)
	if err != nil {
		return state, nil, err
	}
	defer func() {
		if verified == nil {
			namespace.close()
		}
	}()
	if namespace.id != current.NetNS {
		state.State = "stale"
		return state, nil, nil
	}
	output, err := commands.ipWithNamespace(ctx, namespace, true, "-j", "-N", "-d", "address", "show")
	var inside []link
	if err == nil {
		err = json.Unmarshal(output, &inside)
	}
	if err != nil {
		return state, nil, err
	}
	if err := namespace.confirm(endpoint.PID); err != nil {
		return state, nil, err
	}
	peer, found := findLink(inside, containerInterface)
	state.IPv4 = statusIPv4(peer)
	if !found || peer.LinkInfo.Kind != "veth" || host.Peer <= 0 || host.Peer != peer.Index || peer.Peer != host.Index || !hasStatusPrefix(peer, current.CIDR) {
		state.State = "stale"
		return state, nil, nil
	}
	state.State = "attached"
	if !slices.Contains(host.Flags, "UP") || !slices.Contains(peer.Flags, "UP") {
		state.State = "link_down"
	}
	return state, namespace, nil
}

func hasStatusPrefix(iface link, prefix netip.Prefix) bool {
	for _, address := range iface.Addresses {
		if address.Family == "inet" && netip.PrefixFrom(address.Local, address.Bits) == prefix {
			return true
		}
	}
	return false
}
