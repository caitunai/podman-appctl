package network

import (
	"fmt"
	"net/netip"

	"github.com/caitunai/appnet/internal/config"
)

// resolveServiceIPv4 must run under the exclusive service store lock.
func (store *serviceStore) resolveServiceIPv4(service string, entry Registration, host config.HostNetwork) (Registration, error) {
	if !entry.IPv4.IsValid() {
		if pending, exists := store.attachments[service]; exists {
			// A previous attach can have saved its network record before publishing the registry.
			entry.IPv4 = pending.Registration.IPv4
		} else {
			entry.IPv4 = store.allocateServiceIPv4(host)
			if !entry.IPv4.IsValid() {
				return Registration{}, fmt.Errorf("no free Appnet IPv4 addresses on bridge %q (%s)", host.Bridge, host.Subnet)
			}
		}
	}
	if !usableContainerIPv4(host, entry.IPv4) {
		return Registration{}, fmt.Errorf("IPv4 address %s is not available for a service in %s", entry.IPv4, host.Subnet)
	}
	if err := checkRegistrationConflict(store.entries, service, entry); err != nil {
		return Registration{}, err
	}
	for name, other := range store.attachments {
		if name == service && other.Registration != entry || name != service &&
			(other.Registration.IPv4 == entry.IPv4 || entry.sameTarget(other.Registration)) {
			return Registration{}, fmt.Errorf("registration conflicts with the runtime record for %q", name)
		}
	}
	return entry, nil
}

func (store *serviceStore) allocateServiceIPv4(host config.HostNetwork) netip.Addr {
	used := make(map[netip.Addr]bool, len(store.entries)+len(store.attachments))
	for _, entry := range store.entries {
		used[entry.IPv4] = true
	}
	for _, current := range store.attachments {
		used[current.Registration.IPv4] = true
	}
	for addr := host.Subnet.Addr().Next(); host.Subnet.Contains(addr); addr = addr.Next() {
		if !used[addr] && usableContainerIPv4(host, addr) {
			return addr
		}
	}
	return netip.Addr{}
}

func usableContainerIPv4(host config.HostNetwork, addr netip.Addr) bool {
	return addr.IsGlobalUnicast() && host.Subnet.Contains(addr) && addr != host.Subnet.Addr() &&
		addr != host.Gateway.Addr() && host.Subnet.Contains(addr.Next())
}
