package network

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"slices"

	"github.com/caitunai/appnet/internal/config"
	"github.com/caitunai/appnet/internal/identity"
)

// ReadServiceIP reports the live Appnet address of one authorized service.
func ReadServiceIP(ctx context.Context, log io.Writer, service, member string) (ServiceIP, error) {
	caller, err := identity.PrivilegedUID()
	if err != nil {
		return ServiceIP{}, err
	}
	if !serviceName.MatchString(service) {
		return ServiceIP{}, fmt.Errorf("invalid service name %q", service)
	}
	store, err := openStatusStore(registryDirectory, runtimeDirectory)
	if err != nil {
		return ServiceIP{}, err
	}
	defer store.close()
	entry, registered := store.entries[service]
	if !registered {
		return ServiceIP{}, errors.New("service is not registered")
	}
	if err := authorizeService(caller, service, entry); err != nil {
		return ServiceIP{}, err
	}
	if member != "" && entry.PodName == "" {
		return ServiceIP{}, errors.New("--member requires a registered pod")
	}
	current, attached := store.attachments[service]
	if !attached {
		return ServiceIP{}, errors.New("service has no live Appnet attachment")
	}
	networks, err := config.LoadNetworks()
	if err != nil {
		return ServiceIP{}, err
	}
	host, err := networks.Bridge(entry.BridgeName)
	if err != nil {
		return ServiceIP{}, err
	}
	client, err := newPodmanClient(entry.OwnerUID, log)
	if err != nil {
		return ServiceIP{}, err
	}
	endpoint, pod, err := client.inspectIPWorkload(ctx, current)
	if err != nil {
		return ServiceIP{}, err
	}
	commands := serviceCommands{log: log}
	links, err := commands.links(ctx, nil)
	if err != nil {
		return ServiceIP{}, err
	}
	state, namespace, err := commands.inspectAttachment(ctx, current, endpoint, host.Bridge, links)
	if err != nil {
		return ServiceIP{}, err
	}
	if namespace != nil {
		defer namespace.close()
	}
	if namespace == nil || state.State != "attached" {
		return ServiceIP{}, fmt.Errorf("service has no usable Appnet IPv4 address (attachment %s)", state.State)
	}
	result := ServiceIP{
		Version: 1, Service: service, Kind: "container", Name: entry.ContainerName, ID: endpoint.ID,
		Bridge: host.Bridge, IPv4: current.CIDR.Addr(), Members: []ServiceIPMember{},
	}
	if pod.ID != "" {
		result.Kind, result.Name, result.ID = "pod", pod.Name, pod.ID
		result.Members, err = client.runningIPMembers(ctx, pod, namespace, result.IPv4, member)
		if err != nil {
			return ServiceIP{}, err
		}
		if err := namespace.confirm(endpoint.PID); err != nil {
			return ServiceIP{}, err
		}
	}
	return result, nil
}

func (client podmanClient) inspectIPWorkload(ctx context.Context, current attachment) (inspectedContainer, inspectedPod, error) {
	entry := current.Registration
	if entry.PodName == "" {
		container, err := client.inspect(ctx, entry.ContainerName)
		if err == nil && container.Infra {
			err = fmt.Errorf("container %q is a pod infra container", entry.ContainerName)
		}
		return container, inspectedPod{}, err
	}
	pod, err := client.inspectPod(ctx, entry.PodName)
	if err != nil {
		return inspectedContainer{}, inspectedPod{}, err
	}
	if !pod.SharesNet || pod.ID != current.PodID || pod.InfraID != current.ContainerID {
		return inspectedContainer{}, inspectedPod{}, fmt.Errorf("pod %q no longer matches the Appnet attachment", pod.Name)
	}
	infra, err := client.inspect(ctx, pod.InfraID)
	if err == nil && (!infra.Infra || infra.PodID != pod.ID) {
		err = fmt.Errorf("infra container %q does not belong to pod %q", infra.ID, pod.Name)
	}
	return infra, pod, err
}

func (client podmanClient) runningIPMembers(ctx context.Context, pod inspectedPod, namespace *pinnedNetwork, ipv4 netip.Addr, selector string) ([]ServiceIPMember, error) {
	candidates := pod.Members
	if selector != "" {
		index := slices.IndexFunc(candidates, func(member podMember) bool { return member.ID == selector })
		if index == -1 {
			index = slices.IndexFunc(candidates, func(member podMember) bool { return member.Name == selector })
		}
		candidates = nil
		if index >= 0 {
			candidates = pod.Members[index : index+1]
		}
	}
	members := make([]ServiceIPMember, 0, len(candidates))
	for _, member := range candidates {
		if member.ID == pod.InfraID || member.State != "running" {
			continue
		}
		shared, err := client.memberSharesNetwork(ctx, pod.ID, member, namespace)
		if err != nil {
			return nil, err
		}
		if shared {
			members = append(members, ServiceIPMember{Name: member.Name, ID: member.ID, IPv4: ipv4})
		}
	}
	if selector != "" && len(members) == 0 {
		return nil, fmt.Errorf("no running container %q uses pod %q's Appnet network", selector, pod.Name)
	}
	slices.SortFunc(members, func(a, b ServiceIPMember) int { return cmp.Compare(a.Name, b.Name) })
	return members, nil
}
