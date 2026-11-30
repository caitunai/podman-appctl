package network

import (
	"net/netip"
	"strings"
	"testing"
)

func TestServiceHostLifecycle(t *testing.T) {
	const base = "# keep administrator entries\r\n127.0.0.1 localhost\n::1 localhost ip6-localhost\n"
	const current = "10.201.55.20\tappnet-http-test.internal\t# Appnet managed service\n"
	const other = "10.201.55.21\tother.internal\t# Appnet managed service\n"
	const old = "10.201.55.30\tappnet-http-test.internal\t# Appnet managed service\n"
	const service = "appnet-http-test"
	ip := netip.MustParseAddr("10.201.55.20")
	tests := []struct {
		name     string
		contents string
		addr     netip.Addr
		want     string
	}{
		{name: "attach", contents: base + other, addr: ip, want: base + other + current},
		{name: "retry attach", contents: base + current + other, addr: ip, want: base + current + other},
		{name: "update address and remove duplicate", contents: base + old + other + old, addr: ip, want: base + current + other},
		{name: "preserve final line when appending", contents: "127.0.0.1 localhost", addr: ip, want: "127.0.0.1 localhost\n" + current},
		{name: "detach", contents: base + current + other, want: base + other},
		{name: "detach after whitespace edit", contents: base + strings.ReplaceAll(current, "\t", "  "), want: base},
		{name: "retry detach", contents: base + other, want: base + other},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := updateServiceHost(test.contents, service, test.addr)
			if err != nil || got != test.want {
				t.Errorf("updateServiceHost() = %q, %v, want %q, nil", got, err, test.want)
			}
		})
	}
}

func TestServiceHostPreservesConflictingRecords(t *testing.T) {
	const service = "appnet-http-test"
	const manual = "192.0.2.3 example APPNET-HTTP-TEST.internal. # local override\n"
	const managed = "10.201.55.21\tAppnet-http-test.internal\t# Appnet managed service\n"
	for _, existing := range []string{manual, managed} {
		ip := netip.MustParseAddr("10.201.55.20")
		if _, err := updateServiceHost(existing, service, ip); err == nil || !strings.Contains(err.Error(), "already belongs to another hosts record") {
			t.Errorf("updateServiceHost(%q) returned %v, want a hostname conflict", existing, err)
		}
		if data, err := updateServiceHost(existing, service, netip.Addr{}); err != nil || data != existing {
			t.Errorf("removing %q changed %q to %q, error %v", service, existing, data, err)
		}
	}
}

func TestPruneServiceHosts(t *testing.T) {
	const manual = "127.0.0.1 localhost\n"
	const active = "10.201.55.20\tactive.internal\t# Appnet managed service\n"
	const stale = "10.201.55.21\tstale.internal\t# Appnet managed service\n"
	const interrupted = "10.201.55.22\tinterrupted.internal\t# Appnet managed service\n"
	entry := Registration{IPv4: netip.MustParseAddr("10.201.55.20")}
	contents := manual + active + stale + interrupted
	store := serviceStore{
		entries: map[string]Registration{"active": entry, "stale": {IPv4: netip.MustParseAddr("10.201.55.21")}},
		attachments: map[string]attachment{
			"active":      {Registration: entry},
			"interrupted": {Registration: Registration{IPv4: netip.MustParseAddr("10.201.55.22")}},
		},
	}
	if got := store.attachedServiceHosts(contents, netip.Prefix{}); got != manual+active {
		t.Errorf("prune with active attachments = %q, want %q", got, manual+active)
	}
	clear(store.attachments)
	if got := store.attachedServiceHosts(contents, netip.Prefix{}); got != manual {
		t.Errorf("prune after boot = %q, want %q", got, manual)
	}
	const foreign = "10.201.56.20\tforeign.internal\t# Appnet managed service\n"
	delete(store.entries, "active")
	if got := store.attachedServiceHosts(contents+foreign, netip.MustParsePrefix("10.201.55.0/24")); got != manual+stale+foreign {
		t.Errorf("prune one bridge = %q, want %q", got, manual+stale+foreign)
	}
}

func TestServiceDNSNames(t *testing.T) {
	for _, name := range []string{"appnet-http-test", "Shop.backend", "3rd", strings.Repeat("a", 63)} {
		if !validServiceDNSName(name) {
			t.Errorf("expected %q to be valid", name)
		}
	}
	for _, name := range []string{"legacy_name", "a..b", "a.", "a.-b", "a.b-", strings.Repeat("a", 64)} {
		if validServiceDNSName(name) {
			t.Errorf("expected %q to be invalid", name)
		}
	}
}
