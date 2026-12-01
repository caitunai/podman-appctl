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
	"strings"

	"github.com/caitunai/appnet/internal/config"
	"github.com/caitunai/appnet/internal/identity"
)

const dnatLoopbackAddress = "127.0.0.1"

type dnatInterface struct {
	link net.Interface
	ipv4 []netip.Addr
}

type dnatPlan struct {
	bridges []net.Interface
	chains  []nftChain
}

// AddDNAT saves and applies an IPv4 port mapping to a registered service.
func AddDNAT(ctx context.Context, log io.Writer, forward DNATForward) error {
	caller, err := identity.PrivilegedUID()
	if err != nil {
		return err
	}
	if err := forward.validate(); err != nil {
		return err
	}
	store, err := openServiceStore(registryDirectory, runtimeDirectory)
	if err != nil {
		return err
	}
	defer store.close()
	if err := store.checkPendingDNAT(); err != nil {
		return err
	}
	forwards, err := store.loadForwards()
	if err != nil {
		return err
	}
	entry, registered := store.entries[forward.Service]
	if !registered {
		return fmt.Errorf("DNAT mapping %s refers to unregistered service %q", forward.key(), forward.Service)
	}
	if err := authorizeService(caller, forward.Service, entry); err != nil {
		return err
	}
	previous, exists := forwards[forward.key()]
	if exists && !sameDNATForward(previous, forward) {
		return fmt.Errorf("host port %s is already registered, remove the existing DNAT mapping first", forward.key())
	}
	run := loggedCommands(log)
	if err := checkDelegatedDNATPorts(ctx, run, caller, forwards, map[forwardPort]DNATForward{forward.key(): forward}); err != nil {
		return err
	}
	networks, err := config.LoadNetworks()
	if err != nil {
		return err
	}
	host, err := networks.Bridge(entry.BridgeName)
	if err != nil {
		return err
	}
	if err := check(ctx, host, run); err != nil {
		return err
	}
	if err := checkBridgeIsolation(ctx, networks, run); err != nil {
		return err
	}
	if forwards == nil {
		forwards = make(map[forwardPort]DNATForward)
	}
	forwards[forward.key()] = forward
	plan, err := resolveDNAT(ctx, run, networks, store.entries, forwards)
	if err != nil {
		return err
	}
	// Persist first so that a live mapping always has a registry entry reserving its target.
	if !exists {
		if err := store.saveForwards(forwards); err != nil {
			return err
		}
	}
	if err := store.applyDNAT(ctx, run, plan); err != nil {
		return fmt.Errorf("DNAT mapping %s is saved but could not be applied, retry dnat add or appnet init: %w", forward.key(), err)
	}
	return nil
}

// RemoveDNAT withdraws an IPv4 host port mapping.
func RemoveDNAT(ctx context.Context, log io.Writer, protocol string, port uint16) error {
	caller, err := identity.PrivilegedUID()
	if err != nil {
		return err
	}
	key := forwardPort{protocol: protocol, port: port}
	if err := key.validate(); err != nil {
		return err
	}
	store, err := openServiceStore(registryDirectory, runtimeDirectory)
	if err != nil {
		return err
	}
	defer store.close()
	if err := store.checkPendingDNAT(); err != nil {
		return err
	}
	forwards, err := store.loadForwards()
	if err != nil {
		return err
	}
	forward, exists := forwards[key]
	if !exists {
		return nil
	}
	if err := authorizeService(caller, forward.Service, store.entries[forward.Service]); err != nil {
		return err
	}
	delete(forwards, key)
	var plan dnatPlan
	run := loggedCommands(log)
	if len(forwards) != 0 {
		networks, err := config.LoadNetworks()
		if err != nil {
			return err
		}
		plan, err = resolveDNAT(ctx, run, networks, store.entries, forwards)
		if err != nil {
			return err
		}
	}
	// Withdraw live rules before deleting the registry entry that reserves the target.
	if err := store.applyDNAT(ctx, run, plan); err != nil {
		return fmt.Errorf("withdraw DNAT mapping %s: %w", key, err)
	}
	return store.saveForwards(forwards)
}

func (store *serviceStore) initializeDNAT(ctx context.Context, networks config.HostNetworks, run commandRunner) error {
	forwards, err := store.loadForwards()
	if err != nil {
		return err
	}
	pending, err := store.loadDNATFile(dnatPendingFile)
	if err != nil {
		return err
	}
	if pending != nil {
		var additions []DNATForward
		for port, forward := range pending {
			if previous, exists := forwards[port]; !exists || !sameDNATForward(previous, forward) {
				additions = append(additions, forward)
			}
		}
		plan, err := resolveDNATUpdate(ctx, run, networks, store.entries, pending, additions)
		if err != nil {
			return fmt.Errorf("resolve pending DNAT batch: %w", err)
		}
		return store.finishDNATBatch(ctx, run, plan)
	}
	plan, err := resolveDNAT(ctx, run, networks, store.entries, forwards)
	if err != nil {
		return err
	}
	return store.applyDNAT(ctx, run, plan)
}

func resolveDNAT(ctx context.Context, run commandRunner, networks config.HostNetworks, entries map[string]Registration, forwards map[forwardPort]DNATForward, requiredBridges ...string) (dnatPlan, error) {
	if len(forwards) == 0 {
		return dnatPlan{}, nil
	}
	interfaces, err := physicalInterfaces()
	if err != nil {
		return dnatPlan{}, err
	}
	state, err := inspectHost(ctx, run)
	if err != nil {
		return dnatPlan{}, err
	}
	active, err := activeDNATBridges(state, networks)
	if err != nil {
		return dnatPlan{}, err
	}
	for _, bridge := range requiredBridges {
		if _, ready := active[bridge]; !ready {
			return dnatPlan{}, fmt.Errorf("bridge %q is not ready for DNAT", bridge)
		}
	}
	return buildDNAT(networks, active, entries, forwards, interfaces)
}

func activeDNATBridges(state hostState, networks config.HostNetworks) (map[string]net.Interface, error) {
	active := make(map[string]net.Interface)
	var issues []error
	for _, host := range networks {
		ready, err := state.assess(host)
		if err != nil {
			issues = append(issues, fmt.Errorf("check bridge %q for DNAT: %w", host.Bridge, err))
			continue
		}
		if !ready.bridgeUp || !ready.gatewaySet || !ready.forwarding {
			continue
		}
		for _, port := range state.links {
			if port.Name == host.Bridge {
				active[host.Bridge] = net.Interface{Name: port.Name, Index: port.Index}
				break
			}
		}
	}
	return active, errors.Join(issues...)
}

func physicalInterfaces() ([]dnatInterface, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil, fmt.Errorf("list host interfaces: %w", err)
	}
	physical, err := deviceBackedInterfaces("/sys/class/net", interfaces)
	if err != nil {
		return nil, err
	}
	result := make([]dnatInterface, 0, len(physical))
	for _, link := range physical {
		addresses, err := link.Addrs()
		if err != nil {
			return nil, fmt.Errorf("list addresses for network interface %q: %w", link.Name, err)
		}
		iface := dnatInterface{link: link}
		for _, address := range addresses {
			value, _, _ := strings.Cut(address.String(), "/")
			if ip, err := netip.ParseAddr(value); err == nil && ip.Is4() {
				iface.ipv4 = append(iface.ipv4, ip)
			}
		}
		result = append(result, iface)
	}
	return result, nil
}

func deviceBackedInterfaces(sysfs string, interfaces []net.Interface) ([]net.Interface, error) {
	var physical []net.Interface
	for _, iface := range interfaces {
		if iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		if _, err := os.Stat(filepath.Join(sysfs, iface.Name, "device")); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("inspect device for network interface %q: %w", iface.Name, err)
		}
		physical = append(physical, iface)
	}
	slices.SortFunc(physical, func(a, b net.Interface) int { return cmp.Compare(a.Name, b.Name) })
	return physical, nil
}

func buildDNAT(networks config.HostNetworks, active map[string]net.Interface, entries map[string]Registration, forwards map[forwardPort]DNATForward, interfaces []dnatInterface) (dnatPlan, error) {
	ports := slices.SortedFunc(maps.Keys(forwards), func(a, b forwardPort) int {
		return cmp.Or(cmp.Compare(a.protocol, b.protocol), cmp.Compare(a.port, b.port))
	})
	prerouting := nftChain{name: "prerouting", kind: "nat", hook: "prerouting", priority: -99}
	output := nftChain{name: "output", kind: "nat", hook: "output", priority: -99}
	postrouting := nftChain{name: "postrouting", kind: "nat", hook: "postrouting", priority: 101}
	// Reject loopback addresses already on the wire, before conntrack can rewrite genuine replies.
	guard := nftChain{name: "loopback_guard", kind: "filter", hook: "prerouting", priority: -310}
	used := make(map[string]bool)
	for _, port := range ports {
		forward := forwards[port]
		entry, ok := entries[forward.Service]
		if !ok {
			return dnatPlan{}, fmt.Errorf("DNAT mapping %s refers to unregistered service %q", port, forward.Service)
		}
		host, err := networks.Bridge(entry.BridgeName)
		if err != nil {
			return dnatPlan{}, fmt.Errorf("DNAT mapping %s: %w", port, err)
		}
		if !usableContainerIPv4(host, entry.IPv4) {
			return dnatPlan{}, fmt.Errorf("DNAT target %s for service %q is not a usable container address in %s", entry.IPv4, forward.Service, host.Subnet)
		}
		bridge, ready := active[host.Bridge]
		if !ready {
			continue
		}
		used[host.Bridge] = true
		target := netip.AddrPortFrom(entry.IPv4, forward.ContainerPort)
		forwardTo := fmt.Sprintf("%s dport %d counter dnat to %s", port.protocol, port.port, target)
		addresses := []netip.Addr{netip.MustParseAddr(dnatLoopbackAddress)}
		for _, iface := range interfaces {
			if !slices.Contains(forward.ExcludeInterfaces, iface.link.Name) {
				prerouting.rules = append(prerouting.rules, nftInterfaceRule("iif", iface.link, "fib daddr type local "+forwardTo))
				addresses = append(addresses, iface.ipv4...)
			}
		}
		slices.SortFunc(addresses, netip.Addr.Compare)
		for _, address := range slices.Compact(addresses) {
			statement := fmt.Sprintf("ip daddr %s %s", address, forwardTo)
			output.rules = append(output.rules, nftRule{command: statement, listing: statement})
		}
		// Give localhost clients a reachable source address in the container's namespace.
		statement := fmt.Sprintf("ip saddr 127.0.0.0/8 ip daddr %s %s dport %d ct original ip daddr %s ct original proto-dst %d counter snat to %s",
			entry.IPv4, port.protocol, target.Port(), dnatLoopbackAddress, port.port, host.Gateway.Addr())
		postrouting.rules = append(postrouting.rules, nftInterfaceRule("oif", bridge, statement))
	}
	if len(used) == 0 {
		return dnatPlan{}, nil
	}
	plan := dnatPlan{}
	for _, host := range networks {
		if used[host.Bridge] {
			bridge := active[host.Bridge]
			plan.bridges = append(plan.bridges, bridge)
			guard.rules = append(guard.rules, nftInterfaceRule("iif", bridge, "ip saddr 127.0.0.0/8 drop"),
				nftInterfaceRule("iif", bridge, "ip daddr 127.0.0.0/8 drop"))
		}
	}
	plan.chains = []nftChain{prerouting, output, postrouting, guard}
	return plan, nil
}

func (store *serviceStore) applyDNAT(ctx context.Context, run commandRunner, plan dnatPlan) error {
	if err := store.restoreDNATLoopback(ctx, run, plan.bridges); err != nil {
		return err
	}
	if err := applyNATTable(ctx, run, "appnet_dnat", plan.chains); err != nil {
		return err
	}
	for _, bridge := range plan.bridges {
		if err := store.enableDNATLoopback(ctx, run, bridge); err != nil {
			return err
		}
	}
	return nil
}
