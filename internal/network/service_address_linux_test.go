package network

import (
	"net/netip"
	"testing"

	"github.com/caitunai/appnet/internal/config"
)

func TestResolveServiceIPv4SkipsRegistryAndRuntimeReservations(t *testing.T) {
	host := config.HostNetwork{
		Bridge: "br-backend", Subnet: netip.MustParsePrefix("10.201.56.0/29"), Gateway: netip.MustParsePrefix("10.201.56.2/29"),
	}
	store := serviceStore{
		entries: map[string]Registration{"stopped": {IPv4: netip.MustParseAddr("10.201.56.1")}},
		attachments: map[string]attachment{
			"pending": {Registration: Registration{IPv4: netip.MustParseAddr("10.201.56.3")}},
		},
	}
	entry := Registration{Project: "test", OwnerUID: 1000, PodName: "backend", BridgeName: host.Bridge}
	resolved, err := store.resolveServiceIPv4("backend", entry, host)
	if want := netip.MustParseAddr("10.201.56.4"); err != nil || resolved.IPv4 != want {
		t.Fatalf("resolveServiceIPv4() = %s, %v, want %s", resolved.IPv4, err, want)
	}
	for _, ip := range []string{"10.201.56.0", "10.201.56.1", "10.201.56.2", "10.201.56.3", "10.201.56.7", "10.201.55.4"} {
		entry.IPv4 = netip.MustParseAddr(ip)
		if _, err := store.resolveServiceIPv4("backend", entry, host); err == nil {
			t.Errorf("accepted reserved or out-of-range address %s", ip)
		}
	}
	entry.IPv4 = netip.MustParseAddr("10.201.56.6")
	if resolved, err := store.resolveServiceIPv4("backend", entry, host); err != nil || resolved != entry {
		t.Fatalf("manual address did not survive: %v, %v", resolved, err)
	}
}

func TestResolveServiceIPv4ReusesPendingAddressAndDetectsExhaustion(t *testing.T) {
	host := config.HostNetwork{
		Bridge: "br-app", Subnet: netip.MustParsePrefix("10.201.55.0/30"), Gateway: netip.MustParsePrefix("10.201.55.1/30"),
	}
	entry := Registration{Project: "demo", OwnerUID: 1000, ContainerName: "web"}
	pending := entry
	pending.IPv4 = netip.MustParseAddr("10.201.55.2")
	store := serviceStore{attachments: map[string]attachment{"web": {Registration: pending}}}
	if resolved, err := store.resolveServiceIPv4("web", entry, host); err != nil || resolved != pending {
		t.Fatalf("pending address did not survive: %v, %v", resolved, err)
	}
	entry.ContainerName = "other"
	if _, err := store.resolveServiceIPv4("web", entry, host); err == nil {
		t.Fatal("another target took over the pending address")
	}
	if _, err := store.resolveServiceIPv4("other", entry, host); err == nil {
		t.Fatal("allocated an address from a full subnet")
	}
	delete(store.attachments, "web")
	if resolved, err := store.resolveServiceIPv4("other", entry, host); err != nil || resolved.IPv4 != pending.IPv4 {
		t.Fatalf("released address was not allocated again: %v, %v", resolved, err)
	}
}

func TestOnlyRequestedRegistrationAllowsOmittedAddress(t *testing.T) {
	entry := Registration{Project: "demo", OwnerUID: 1000, ContainerName: "web"}
	if err := entry.validate("web", false); err != nil {
		t.Fatalf("optional IP rejected: %v", err)
	}
	if err := entry.validate("web", true); err == nil {
		t.Fatal("stored registration was accepted without an address")
	}
	entry.IPv4 = netip.MustParseAddr("0.0.0.0")
	if err := entry.validate("web", false); err == nil {
		t.Fatal("explicit unspecified address was accepted")
	}
}
