package network

import (
	"io"
	"net/netip"
	"slices"
	"testing"

	"github.com/caitunai/appnet/internal/config"
)

func TestInventoryOnlyOffersVerifiedServiceAddresses(t *testing.T) {
	ipv4 := netip.MustParseAddr("10.201.55.30")
	service := StatusService{
		Service: "web", ExpectedIPv4: ipv4, Workload: StatusWorkload{Kind: "pod", Name: "web-pod"},
		Hosts: StatusHosts{Name: "web.internal", State: "present"},
	}
	for _, state := range []string{"attached", "detached", "link_down", "stale", "unknown"} {
		service.Attachment = StatusAttachment{State: state, IPv4: []netip.Addr{ipv4}}
		got := serviceListEntry(service)
		if got.IPv4.IsValid() != (state == "attached") || got.RegisteredIPv4 != ipv4 || got.Domain != "web.internal" || got.AttachmentState != state {
			t.Errorf("serviceListEntry() = %+v for attachment state %q", got, state)
		}
	}
}

func TestDNSInventoryDistinguishesMissingMismatchedAndOrphanedRecords(t *testing.T) {
	webIP := netip.MustParseAddr("10.201.55.30")
	workerIP := netip.MustParseAddr("10.201.55.31")
	idleIP := netip.MustParseAddr("10.201.55.32")
	entries := map[string]Registration{"web": {IPv4: webIP}, "worker": {IPv4: workerIP}, "idle": {IPv4: idleIP}}
	managed := map[string][]netip.Addr{"web": {webIP}, "worker": {webIP}, "orphan": {workerIP}}
	items := dnsListEntries(entries, managed, true)
	if len(items) != 4 {
		t.Fatalf("dnsListEntries() = %+v", items)
	}
	if items[0].Service != "idle" || items[0].State != "missing" || len(items[0].HostsIPv4) != 0 ||
		items[1].Service != "orphan" || items[1].State != "orphaned" || items[1].RegisteredIPv4.IsValid() ||
		items[2].Service != "web" || items[2].State != "present" ||
		items[3].Service != "worker" || items[3].State != "mismatch" || items[3].RegisteredIPv4 != workerIP ||
		!slices.Equal(items[3].HostsIPv4, []netip.Addr{webIP}) {
		t.Fatalf("unexpected DNS entries: %+v", items)
	}
}

func TestVethInventoryPreservesRecordWhenHostInterfaceDisappears(t *testing.T) {
	query := statusQuery{report: newStatusReport(), commands: serviceCommands{log: io.Discard}}
	item := VethListEntry{Service: "web", HostInterface: "apabcde234567f", RegisteredIPv4: netip.MustParseAddr("10.201.55.30"), State: "unknown"}
	got := query.observeVeth(t.Context(), item, attachment{HostInterface: item.HostInterface}, []link{{Name: "br-app"}})
	if got.State != "missing" || got.HostInterface != item.HostInterface || got.RegisteredIPv4 != item.RegisteredIPv4 || got.IPv4.IsValid() || !query.report.Complete {
		t.Fatalf("observeVeth() = %+v, report complete = %t", got, query.report.Complete)
	}
}

func TestInventoryGroupsPublishedDomainsByRegisteredBridge(t *testing.T) {
	primary := config.HostNetwork{Primary: true, Bridge: "br-app", Subnet: netip.MustParsePrefix("10.201.55.0/24")}
	backend := config.HostNetwork{Bridge: "br-backend", Subnet: netip.MustParsePrefix("10.201.56.0/24")}
	webIP := netip.MustParseAddr("10.201.55.30")
	apiIP := netip.MustParseAddr("10.201.56.31")
	dbIP := netip.MustParseAddr("10.201.56.32")
	entries := map[string]Registration{
		"web": {IPv4: webIP}, "api": {BridgeName: "br-backend", IPv4: apiIP}, "db": {BridgeName: "br-backend", IPv4: dbIP},
	}
	managed := map[string][]netip.Addr{"web": {webIP}, "api": {apiIP}, "db": {webIP}, "orphan": {dbIP}}
	got := registeredBridgeDomains(config.HostNetworks{primary, backend}, entries, managed)
	if len(got) != 2 || !slices.Equal(got["br-app"], []string{"web.internal"}) || !slices.Equal(got["br-backend"], []string{"api.internal"}) {
		t.Fatalf("registeredBridgeDomains() = %v", got)
	}
}
