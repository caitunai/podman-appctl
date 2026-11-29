package network

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/caitunai/appnet/internal/config"
)

const (
	registryDirectory  = "/var/lib/appnet"
	runtimeDirectory   = "/run/appnet"
	serviceVersion     = 1
	containerInterface = "eth0"
)

var (
	serviceName  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,127}$`)
	hostVethName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,2}[a-z2-7]{12}$`)
	containerID  = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

type namespaceID struct {
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
}

type attachment struct {
	Registration  Registration `json:"registration"`
	ContainerID   string       `json:"container_id"`
	PodID         string       `json:"pod_id,omitempty"`
	NetNS         namespaceID  `json:"netns"`
	Bridge        string       `json:"bridge"`
	CIDR          netip.Prefix `json:"cidr"`
	Gateway       netip.Addr   `json:"gateway"`
	HostInterface string       `json:"host_interface"`
	VethGroup     uint32       `json:"veth_group"`
}

func (entry Registration) validate(service string) error {
	if !serviceName.MatchString(service) || !serviceName.MatchString(entry.Project) {
		return fmt.Errorf("invalid service or project name for %q", service)
	}
	if (entry.ContainerName == "") == (entry.PodName == "") ||
		entry.ContainerName != "" && !serviceName.MatchString(entry.ContainerName) || entry.PodName != "" && !serviceName.MatchString(entry.PodName) {
		return fmt.Errorf("service %q requires exactly one valid container or pod name", service)
	}
	if entry.OwnerUID == 0 || entry.OwnerUID == ^uint32(0) {
		return fmt.Errorf("service %q requires a valid rootless owner UID", service)
	}
	if !entry.IPv4.Is4() || !entry.IPv4.IsGlobalUnicast() {
		return fmt.Errorf("service %q requires a unicast IPv4 address", service)
	}
	return nil
}

func (entry Registration) sameTarget(other Registration) bool {
	return entry.OwnerUID == other.OwnerUID && entry.ContainerName == other.ContainerName && entry.PodName == other.PodName
}

func serviceNetwork(service string, entry Registration, current attachment) ServiceNetwork {
	result := ServiceNetwork{Version: serviceVersion, Service: service, Registration: entry}
	if current.HostInterface != "" {
		if entry.PodName != "" {
			result.PodID = current.PodID
			result.InfraContainerID = current.ContainerID
		} else {
			result.ContainerID = current.ContainerID
		}
		result.Bridge = current.Bridge
		result.CIDR = current.CIDR.String()
		result.Gateway = current.Gateway.String()
		result.HostInterface = current.HostInterface
		result.ContainerInterface = containerInterface
	}
	return result
}

func serviceCaller() (uint32, error) {
	if os.Geteuid() != 0 {
		return 0, errors.New("changing service networking requires root or an authorized sudo rule")
	}
	if uid := os.Getuid(); uid != 0 {
		return uint32(uid), nil
	}
	if sudoUID, set := os.LookupEnv("SUDO_UID"); set {
		uid, err := strconv.ParseUint(sudoUID, 10, 32)
		if err != nil || uid == uint64(^uint32(0)) {
			return 0, errors.New("invalid SUDO_UID for service operation")
		}
		return uint32(uid), nil
	}
	return 0, nil
}

func authorizeService(caller uint32, service string, entry Registration) error {
	if caller != 0 && caller != entry.OwnerUID {
		return fmt.Errorf("UID %d is not authorized for service %q", caller, service)
	}
	return nil
}

// Attach connects a registered service and returns its effective network settings.
func Attach(ctx context.Context, log io.Writer, service, bridge string, requested *Registration) (ServiceNetwork, error) {
	caller, err := serviceCaller()
	if err != nil {
		return ServiceNetwork{}, err
	}
	if !serviceName.MatchString(service) {
		return ServiceNetwork{}, fmt.Errorf("invalid service name %q", service)
	}
	if requested != nil {
		if caller != 0 {
			return ServiceNetwork{}, errors.New("service registration requires the administrator root entry point")
		}
		if err := requested.validate(service); err != nil {
			return ServiceNetwork{}, err
		}
	}
	store, err := openServiceStore(registryDirectory, runtimeDirectory)
	if err != nil {
		return ServiceNetwork{}, err
	}
	defer store.close()
	result, err := store.attach(ctx, serviceCommands{log: log}, caller, service, bridge, requested)
	if err != nil {
		return ServiceNetwork{}, fmt.Errorf("attach service %q: %w", service, err)
	}
	return result, nil
}

func (store *serviceStore) attach(ctx context.Context, commands serviceCommands, caller uint32, service, bridge string, requested *Registration) (_ ServiceNetwork, resultErr error) {
	entry, registered := store.entries[service]
	if !registered {
		if requested == nil {
			return ServiceNetwork{}, errors.New("service is not registered")
		}
		entry = *requested
	} else if requested != nil {
		candidate := *requested
		candidate.BridgeName = entry.BridgeName
		if candidate != entry {
			return ServiceNetwork{}, errors.New("registration differs from the existing entry")
		}
	}
	if err := authorizeService(caller, service, entry); err != nil {
		return ServiceNetwork{}, err
	}
	networks, err := config.LoadNetworks()
	if err != nil {
		return ServiceNetwork{}, err
	}
	selected := entry.BridgeName
	if !registered && bridge != "" {
		selected = bridge
	}
	host, err := networks.Bridge(selected)
	if err != nil {
		return ServiceNetwork{}, err
	}
	if !registered && !host.Primary {
		entry.BridgeName = host.Bridge
	}
	if bridge != "" && bridge != host.Bridge {
		return ServiceNetwork{}, fmt.Errorf("service %q belongs to bridge %q, not %q", service, host.Bridge, bridge)
	}
	publishDNS := validServiceDNSName(service)
	if !publishDNS {
		if !registered {
			return ServiceNetwork{}, fmt.Errorf("service %q cannot form a valid hostname with the .internal suffix", service)
		}
		if _, err := fmt.Fprintf(commands.log, "Skipping DNS for legacy service %q: its name cannot form a valid .internal hostname\n", service); err != nil {
			return ServiceNetwork{}, fmt.Errorf("log DNS diagnostic: %w", err)
		}
	}
	if err := checkRegistrationConflict(store.entries, service, entry); err != nil {
		return ServiceNetwork{}, err
	}
	for name, other := range store.attachments {
		if name == service && other.Registration != entry || name != service &&
			(other.Registration.IPv4 == entry.IPv4 || entry.sameTarget(other.Registration)) {
			return ServiceNetwork{}, fmt.Errorf("registration conflicts with the runtime record for %q", name)
		}
	}
	if !usableContainerIPv4(host, entry.IPv4) {
		return ServiceNetwork{}, fmt.Errorf("IPv4 address %s is not available for a service in %s", entry.IPv4, host.Subnet)
	}
	if err := check(ctx, host, commands.host); err != nil {
		return ServiceNetwork{}, err
	}
	if err := checkBridgeIsolation(ctx, networks, commands.host); err != nil {
		return ServiceNetwork{}, err
	}
	client, err := newPodmanClient(entry.OwnerUID, commands.log)
	if err != nil {
		return ServiceNetwork{}, err
	}
	endpoint, err := client.inspectEndpoint(ctx, entry)
	if err != nil {
		return ServiceNetwork{}, err
	}
	container := endpoint.Container
	if !container.readyForAttach() {
		if entry.PodName != "" {
			return ServiceNetwork{}, fmt.Errorf("create pod %q with --network=none and initialize its infra container %s before attach (state %s, network %s, PID %d)",
				entry.PodName, container.ID, container.State, container.Mode, container.PID)
		}
		return ServiceNetwork{}, fmt.Errorf("container %q must be created with --network=none and initialized before attach (state %s, network %s, PID %d)",
			entry.ContainerName, container.State, container.Mode, container.PID)
	}
	ns, err := pinContainerNetwork(container.PID, entry.OwnerUID)
	if err != nil {
		return ServiceNetwork{}, err
	}
	defer ns.close()
	confirmed, err := client.inspectEndpoint(ctx, entry)
	if err != nil {
		return ServiceNetwork{}, err
	}
	if confirmed != endpoint {
		return ServiceNetwork{}, errors.New("Podman target changed while opening the network namespace")
	}
	if err := ns.confirm(container.PID); err != nil {
		return ServiceNetwork{}, err
	}
	for name, other := range store.attachments {
		if name != service && (other.NetNS == ns.id || other.ContainerID == container.ID || endpoint.PodID != "" && other.PodID == endpoint.PodID) {
			return ServiceNetwork{}, fmt.Errorf("Podman target or its network namespace is already attached by service %q", name)
		}
	}
	current, exists := store.attachments[service]
	cidr := netip.PrefixFrom(entry.IPv4, host.Subnet.Bits())
	if exists && (current.ContainerID != container.ID || current.PodID != endpoint.PodID || current.NetNS != ns.id) {
		if current.ContainerID != container.ID || current.PodID != endpoint.PodID {
			if current.PodID != "" {
				if _, err := client.requirePodStopped(ctx, current.PodID); err != nil {
					return ServiceNetwork{}, err
				}
			}
			if err := client.requireStopped(ctx, current.ContainerID); err != nil {
				return ServiceNetwork{}, err
			}
		}
		if err := commands.removeVeth(ctx, current); err != nil {
			return ServiceNetwork{}, err
		}
		exists = false
	}
	if exists {
		if current.Bridge != host.Bridge || current.CIDR != cidr || current.Gateway != host.Gateway.Addr() || current.VethGroup != host.VethGroup {
			return ServiceNetwork{}, errors.New("host configuration changed since attachment, detach the stopped service first")
		}
	} else {
		links, err := commands.links(ctx, nil)
		if err != nil {
			return ServiceNetwork{}, err
		}
		name, err := store.vethName(host.VethPrefix, links)
		if err != nil {
			return ServiceNetwork{}, err
		}
		current = attachment{
			Registration:  entry,
			ContainerID:   container.ID,
			PodID:         endpoint.PodID,
			NetNS:         ns.id,
			Bridge:        host.Bridge,
			CIDR:          cidr,
			Gateway:       host.Gateway.Addr(),
			HostInterface: name,
			VethGroup:     host.VethGroup,
		}
		store.attachments[service] = current
		if err := store.saveAttachments(); err != nil {
			return ServiceNetwork{}, err
		}
		defer func() {
			if resultErr != nil {
				if err := store.rollbackAttachment(ctx, commands, client, service, current); err != nil {
					resultErr = errors.Join(resultErr, fmt.Errorf("roll back attachment: %w", err))
				}
			}
		}()
	}
	if err := commands.connect(ctx, ns, current); err != nil {
		return ServiceNetwork{}, err
	}
	if err := ns.confirm(container.PID); err != nil {
		return ServiceNetwork{}, err
	}
	if !registered {
		store.entries[service] = entry
		if err := store.saveRegistry(); err != nil {
			return ServiceNetwork{}, err
		}
	}
	if publishDNS {
		if err := setServiceHost(service, entry.IPv4); err != nil {
			if !registered {
				delete(store.entries, service)
				if registryErr := store.saveRegistry(); registryErr != nil {
					err = errors.Join(err, fmt.Errorf("roll back service registration: %w", registryErr))
				}
			}
			return ServiceNetwork{}, err
		}
	}
	result := serviceNetwork(service, entry, current)
	result.Attached = true
	return result, nil
}

func usableContainerIPv4(host config.HostNetwork, addr netip.Addr) bool {
	return host.Subnet.Contains(addr) && addr != host.Subnet.Addr() && addr != host.Gateway.Addr() && host.Subnet.Contains(addr.Next())
}

func (store *serviceStore) vethName(prefix string, links []link) (string, error) {
	used := make(map[string]bool, len(links)+len(store.attachments))
	for _, iface := range links {
		used[iface.Name] = true
		for _, alias := range iface.AltNames {
			used[alias] = true
		}
	}
	for _, current := range store.attachments {
		used[current.HostInterface] = true
	}
	for range 8 {
		name := prefix + strings.ToLower(rand.Text()[:12])
		if !used[name] {
			return name, nil
		}
	}
	return "", fmt.Errorf("no available host veth name with prefix %q, retry attach", prefix)
}

func (store *serviceStore) rollbackAttachment(ctx context.Context, commands serviceCommands, client podmanClient, service string, current attachment) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if current.PodID != "" {
		pod, found, err := client.lookupPod(cleanup, current.PodID)
		if err != nil {
			return fmt.Errorf("confirm pod state before cleanup: %w", err)
		}
		if found {
			if err := pod.requireInactiveMembers(); err != nil {
				return err
			}
		}
	}
	container, found, err := client.lookup(cleanup, current.ContainerID)
	if err != nil {
		return fmt.Errorf("confirm container state before cleanup: %w", err)
	}
	if found {
		switch container.State {
		case "configured", "created", podmanStateInitialized, "stopped", "exited", "dead":
		default:
			return fmt.Errorf("preserving the attachment for container in state %q", container.State)
		}
	}
	if err := commands.removeVeth(cleanup, current); err != nil {
		return err
	}
	delete(store.attachments, service)
	return store.saveAttachments()
}

// Detach disconnects a stopped service and optionally removes its registration.
func Detach(ctx context.Context, log io.Writer, service, bridge string, remove bool) (ServiceNetwork, error) {
	caller, err := serviceCaller()
	if err != nil {
		return ServiceNetwork{}, err
	}
	if !serviceName.MatchString(service) {
		return ServiceNetwork{}, fmt.Errorf("invalid service name %q", service)
	}
	if remove && caller != 0 {
		return ServiceNetwork{}, errors.New("removing registration requires the administrator root entry point")
	}
	store, err := openServiceStore(registryDirectory, runtimeDirectory)
	if err != nil {
		return ServiceNetwork{}, err
	}
	defer store.close()
	result, err := store.detach(ctx, serviceCommands{log: log}, caller, service, bridge, remove)
	if err != nil {
		return ServiceNetwork{}, fmt.Errorf("detach service %q: %w", service, err)
	}
	return result, nil
}

func (store *serviceStore) detach(ctx context.Context, commands serviceCommands, caller uint32, service, bridge string, remove bool) (ServiceNetwork, error) {
	entry, registered := store.entries[service]
	current, recorded := store.attachments[service]
	if !registered {
		if !recorded || !remove {
			return ServiceNetwork{}, errors.New("service is not registered")
		}
		entry = current.Registration
	}
	if err := authorizeService(caller, service, entry); err != nil {
		return ServiceNetwork{}, err
	}
	if bridge != "" {
		actual := entry.BridgeName
		if recorded {
			actual = current.Bridge
		} else if actual == "" {
			networks, err := config.LoadNetworks()
			if err != nil {
				return ServiceNetwork{}, err
			}
			primary, err := networks.Bridge("")
			if err != nil {
				return ServiceNetwork{}, err
			}
			actual = primary.Bridge
		}
		if bridge != actual {
			return ServiceNetwork{}, fmt.Errorf("service %q belongs to bridge %q, not %q", service, actual, bridge)
		}
	}
	if remove {
		forwards, err := store.loadForwards()
		if err != nil {
			return ServiceNetwork{}, err
		}
		for port, forward := range forwards {
			if forward.Service == service {
				return ServiceNetwork{}, fmt.Errorf("remove DNAT mapping %s before removing service %q", port, service)
			}
		}
	}
	if recorded || remove {
		client, err := newPodmanClient(entry.OwnerUID, commands.log)
		if err != nil {
			return ServiceNetwork{}, err
		}
		if entry.PodName != "" {
			podID, err := client.requirePodStopped(ctx, entry.PodName)
			if err != nil {
				return ServiceNetwork{}, err
			}
			if recorded && current.PodID != podID {
				if _, err := client.requirePodStopped(ctx, current.PodID); err != nil {
					return ServiceNetwork{}, err
				}
			}
		} else if err := client.requireStopped(ctx, entry.ContainerName); err != nil {
			return ServiceNetwork{}, err
		}
		if recorded {
			if err := client.requireStopped(ctx, current.ContainerID); err != nil {
				return ServiceNetwork{}, err
			}
			if err := commands.removeVeth(ctx, current); err != nil {
				return ServiceNetwork{}, err
			}
		}
	}
	if validServiceDNSName(service) {
		if err := setServiceHost(service, netip.Addr{}); err != nil {
			return ServiceNetwork{}, err
		}
	}
	if recorded {
		delete(store.attachments, service)
		if err := store.saveAttachments(); err != nil {
			return ServiceNetwork{}, err
		}
	}
	if remove && registered {
		delete(store.entries, service)
		if err := store.saveRegistry(); err != nil {
			return ServiceNetwork{}, err
		}
	}
	result := serviceNetwork(service, entry, current)
	result.RegistrationRemoved = remove
	return result, nil
}
