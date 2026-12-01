package network

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"

	"github.com/caitunai/appnet/internal/config"
	"github.com/caitunai/appnet/internal/identity"
)

// RemoveService removes a registered Podman target and its Appnet resources.
func RemoveService(ctx context.Context, log io.Writer, service string) error {
	return removeRegisteredService(ctx, log, service, false)
}

// RemovePod removes a registered Pod with no active business containers.
func RemovePod(ctx context.Context, log io.Writer, service string) error {
	return removeRegisteredService(ctx, log, service, true)
}

func removeRegisteredService(ctx context.Context, log io.Writer, service string, podOnly bool) error {
	caller, err := identity.PrivilegedUID()
	if err != nil {
		return err
	}
	if !serviceName.MatchString(service) {
		return fmt.Errorf("invalid service name %q", service)
	}
	store, err := openServiceStore(registryDirectory, runtimeDirectory)
	if err != nil {
		return err
	}
	defer store.close()
	entry, exists := store.removalRegistration(service)
	if !exists {
		return nil
	}
	if err := authorizeService(caller, service, entry); err != nil {
		return err
	}
	if podOnly && entry.PodName == "" {
		return fmt.Errorf("service %q is registered as a standalone container", service)
	}
	networks, err := config.LoadNetworks()
	if err != nil {
		return err
	}
	return store.removeServices(ctx, serviceCommands{log: log}, caller, []string{service}, networks)
}

// RemoveBridge removes a configured bridge and the services that use it.
func RemoveBridge(ctx context.Context, log io.Writer, bridge string) (config.Result, error) {
	caller, err := identity.PrivilegedUID()
	if err != nil {
		return config.Result{}, err
	}
	store, err := openServiceStore(registryDirectory, runtimeDirectory)
	if err != nil {
		return config.Result{}, err
	}
	defer store.close()
	if err := store.checkPendingDNAT(); err != nil {
		return config.Result{}, err
	}
	return config.RemoveBridge(bridge, caller, func(target config.HostNetwork, current, remaining config.HostNetworks) (func() error, error) {
		if err := store.checkRegisteredBridges(current); err != nil {
			return nil, err
		}
		services, err := store.bridgeRemovalServices(caller, target, current)
		if err != nil {
			return nil, err
		}
		return func() error {
			return store.removeBridge(ctx, serviceCommands{log: log}, caller, target, services, current, remaining)
		}, nil
	})
}

func (store *serviceStore) removalRegistration(service string) (Registration, bool) {
	if entry, registered := store.entries[service]; registered {
		return entry, true
	}
	current, recorded := store.attachments[service]
	return current.Registration, recorded
}

func (store *serviceStore) bridgeRemovalServices(caller uint32, target config.HostNetwork, current config.HostNetworks) ([]string, error) {
	services, err := store.bridgeServices(target, current)
	if err != nil {
		return nil, err
	}
	for _, service := range services {
		entry, _ := store.removalRegistration(service)
		if err := authorizeService(caller, service, entry); err != nil {
			return nil, fmt.Errorf("cannot remove bridge %q: %w", target.Bridge, err)
		}
	}
	return services, nil
}

func (store *serviceStore) removeBridge(ctx context.Context, commands serviceCommands, caller uint32, target config.HostNetwork, services []string, current, remaining config.HostNetworks) error {
	ports := make(map[string]attachment)
	for _, service := range services {
		if attached, ok := store.attachments[service]; ok {
			ports[attached.HostInterface] = attached
		}
	}
	if _, err := commands.inspectBridgeRemoval(ctx, target, ports); err != nil {
		return err
	}
	if err := store.removeServices(ctx, commands, caller, services, current); err != nil {
		return err
	}
	if err := store.pruneServiceHosts(target.Subnet); err != nil {
		return err
	}
	// The loopback ownership marker must be reconciled while the bridge still exists.
	if err := store.initializeDNAT(ctx, remaining, commands.host); err != nil {
		return fmt.Errorf("reconcile DNAT after removing bridge %q services: %w", target.Bridge, err)
	}
	found, err := commands.inspectBridgeRemoval(ctx, target, nil)
	if err != nil {
		return err
	}
	if found {
		if _, err := commands.host(ctx, "ip", "link", "delete", "dev", target.Bridge, "type", "bridge"); err != nil {
			return err
		}
	}
	if err := initializeSNAT(ctx, remaining, commands.host); err != nil {
		return fmt.Errorf("reconcile SNAT after removing bridge %q: %w", target.Bridge, err)
	}
	if err := initializeBridgeIsolation(ctx, remaining, commands.host); err != nil {
		return fmt.Errorf("reconcile isolation after removing bridge %q: %w", target.Bridge, err)
	}
	if err := removeBridgeDNS(ctx, target.Gateway.Addr(), remaining, commands.host); err != nil {
		return fmt.Errorf("remove DNS for bridge %q: %w", target.Bridge, err)
	}
	return nil
}

func (store *serviceStore) bridgeServices(target config.HostNetwork, current config.HostNetworks) ([]string, error) {
	services := make(map[string]bool)
	for service, entry := range store.entries {
		host, err := current.Bridge(entry.BridgeName)
		if err != nil {
			return nil, err
		}
		if attached, ok := store.attachments[service]; ok && attached.Bridge != host.Bridge && (host.Bridge == target.Bridge || attached.Bridge == target.Bridge) {
			return nil, fmt.Errorf("service %q registry and attachment disagree about the bridge", service)
		}
		if host.Bridge == target.Bridge {
			services[service] = true
		}
	}
	for service, attached := range store.attachments {
		if attached.Bridge == target.Bridge {
			services[service] = true
		}
	}
	return slices.Sorted(maps.Keys(services)), nil
}

func (commands serviceCommands) inspectBridgeRemoval(ctx context.Context, target config.HostNetwork, ports map[string]attachment) (bool, error) {
	links, err := commands.links(ctx, nil)
	if err != nil {
		return false, err
	}
	bridge, found := findLink(links, target.Bridge)
	if found && (bridge.LinkInfo.Kind != "bridge" || bridge.Master != "" || bridge.Group != strconv.FormatUint(uint64(target.BridgeGroup), 10)) {
		return false, fmt.Errorf("interface %q does not match the configured Appnet bridge", target.Bridge)
	}
	for _, port := range links {
		if port.Master != target.Bridge {
			continue
		}
		attached, owned := ports[port.Name]
		if !owned || port.LinkInfo.Kind != "veth" || port.Group != strconv.FormatUint(uint64(attached.VethGroup), 10) {
			return false, fmt.Errorf("bridge %q has unmanaged or unexpected port %q", target.Bridge, port.Name)
		}
	}
	return found, nil
}

type serviceRemoval struct {
	service string
	client  podmanClient
	group   string
	name    string
	id      string
}

func (store *serviceStore) removeServices(ctx context.Context, commands serviceCommands, caller uint32, names []string, networks config.HostNetworks) error {
	if len(names) == 0 {
		return nil
	}
	if err := store.checkPendingDNAT(); err != nil {
		return err
	}
	removals := make([]serviceRemoval, 0, len(names))
	for _, service := range names {
		entry, registered := store.entries[service]
		attached, recorded := store.attachments[service]
		if !registered {
			entry = attached.Registration
		}
		if err := authorizeService(caller, service, entry); err != nil {
			return err
		}
		if registered && recorded && (!entry.sameTarget(attached.Registration) || entry.IPv4 != attached.Registration.IPv4) {
			return fmt.Errorf("service %q registry and attachment disagree about the Podman target", service)
		}
		client, err := newPodmanClient(entry.OwnerUID, commands.log)
		if err != nil {
			return fmt.Errorf("service %q: %w", service, err)
		}
		removal := serviceRemoval{service: service, client: client, group: "container", name: entry.ContainerName}
		if entry.PodName != "" {
			removal.group, removal.name = "pod", entry.PodName
		}
		id, err := removal.targetID(ctx, attached)
		if err != nil {
			return fmt.Errorf("service %q: %w", service, err)
		}
		removal.id = id
		removals = append(removals, removal)
	}
	// Let Podman recheck pod members before withdrawing DNAT, in case one started after inspection.
	for _, removal := range removals {
		if removal.group == "pod" {
			if err := removal.remove(ctx); err != nil {
				return fmt.Errorf("remove Podman target for service %q: %w", removal.service, err)
			}
		}
	}
	if err := store.withdrawServiceForwards(ctx, commands.host, names, networks); err != nil {
		return err
	}
	for _, removal := range removals {
		if removal.group != "pod" {
			if err := removal.remove(ctx); err != nil {
				return fmt.Errorf("remove Podman target for service %q: %w", removal.service, err)
			}
		}
		if _, err := store.detach(ctx, commands, caller, removal.service, "", true); err != nil {
			return fmt.Errorf("clean up service %q after Podman removal: %w", removal.service, err)
		}
	}
	return nil
}

func (store *serviceStore) withdrawServiceForwards(ctx context.Context, run commandRunner, names []string, networks config.HostNetworks) error {
	forwards, err := store.loadForwards()
	if err != nil {
		return err
	}
	count := len(forwards)
	maps.DeleteFunc(forwards, func(_ forwardPort, forward DNATForward) bool { return slices.Contains(names, forward.Service) })
	if count == len(forwards) {
		return nil
	}
	plan, err := resolveDNAT(ctx, run, networks, store.entries, forwards)
	if err != nil {
		return err
	}
	if err := store.applyDNAT(ctx, run, plan); err != nil {
		return fmt.Errorf("withdraw DNAT for removed services: %w", err)
	}
	return store.saveForwards(forwards)
}

func (removal serviceRemoval) targetID(ctx context.Context, attached attachment) (string, error) {
	if removal.group == "pod" {
		pod, found, err := removal.client.lookupPod(ctx, removal.name)
		if err == nil && !found && attached.PodID != "" {
			pod, found, err = removal.client.lookupPod(ctx, attached.PodID)
		}
		if err != nil || !found {
			return "", err
		}
		if attached.PodID != "" {
			if pod.ID != attached.PodID || (pod.InfraID != "" && pod.InfraID != attached.ContainerID) {
				return "", fmt.Errorf("pod %q does not match the recorded Podman identity", removal.name)
			}
			return pod.ID, pod.requireRemovableMembers()
		}
		if !pod.SharesNet || pod.InfraID == "" {
			return "", fmt.Errorf("pod %q does not match the registered Appnet network", removal.name)
		}
		infra, err := removal.client.inspect(ctx, pod.InfraID)
		if err != nil {
			return "", err
		}
		if !infra.Infra || infra.PodID != pod.ID || infra.Mode != "none" {
			return "", fmt.Errorf("pod %q infra does not match the registered Appnet network", removal.name)
		}
		return pod.ID, pod.requireRemovableMembers()
	}
	container, found, err := removal.client.lookup(ctx, removal.name)
	if err == nil && !found && attached.ContainerID != "" {
		container, found, err = removal.client.lookup(ctx, attached.ContainerID)
	}
	if err != nil || !found {
		return "", err
	}
	if attached.ContainerID != "" && container.ID != attached.ContainerID {
		return "", fmt.Errorf("container %q does not match the recorded Podman identity", removal.name)
	}
	if container.Infra || container.Mode != "none" {
		return "", fmt.Errorf("container %q does not match the registered Appnet network", removal.name)
	}
	if container.PodID != "" {
		pod, err := removal.client.inspectPod(ctx, container.PodID)
		if err != nil {
			return "", err
		}
		if pod.SharesNet {
			return "", fmt.Errorf("container %q shares a pod network, remove the registered pod instead", removal.name)
		}
	}
	return container.ID, nil
}

func (removal serviceRemoval) remove(ctx context.Context) error {
	if removal.id != "" {
		if removal.group == "pod" {
			if err := removal.client.removePod(ctx, removal.id); err != nil {
				return err
			}
		} else if _, err := removal.client.run(ctx, removal.group, "rm", "--force", "--", removal.id); err != nil {
			return err
		}
	}
	// A deployment unit may recreate the name outside Appnet's registry lock.
	id, err := removal.targetID(ctx, attachment{})
	if err != nil {
		return err
	}
	if id != "" {
		return fmt.Errorf("%s %q still exists, disable its deployment unit before retrying", removal.group, removal.name)
	}
	return nil
}
