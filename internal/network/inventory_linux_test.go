package network

import (
	"encoding/json/v2"
	"errors"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/caitunai/appnet/internal/config"
)

func TestDNSInventoryShowsDropInWithoutServiceRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), resolvedDropIn)
	if err := os.WriteFile(path, []byte(resolvedDropInPrefix+"10.201.55.1\n"+resolvedExtra+"10.201.56.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gateways, err := readDNSGateways(path)
	if err != nil {
		t.Fatal(err)
	}
	networks := config.HostNetworks{{Bridge: "br-app", Gateway: netip.MustParsePrefix("10.201.55.1/24")}}
	query := statusQuery{report: newStatusReport(), commands: serviceCommands{log: io.Discard}}
	mainPID := expectedCommand{invocation: "systemctl show --property=MainPID --value systemd-resolved.service", output: "237"}
	sockets := expectedCommand{invocation: "ss -H -4 -lntup sport = :53", output: `udp UNCONN 0 0 10.201.55.1:53 0.0.0.0:* users:(("systemd-resolve",pid=237,fd=1))
tcp LISTEN 0 0 10.201.55.1:53 0.0.0.0:* users:(("systemd-resolve",pid=237,fd=2))
udp UNCONN 0 0 10.201.56.1:53 0.0.0.0:* users:(("systemd-resolve",pid=237,fd=3))
tcp LISTEN 0 0 10.201.56.1:53 0.0.0.0:* users:(("other",pid=88,fd=4))`}
	listeners := query.dnsListeners(t.Context(), gateways, networks, expectCommands(t, []expectedCommand{mainPID, sockets}))
	if len(listeners) != 2 || listeners[0].Bridge != "br-app" || listeners[0].State != "ready" ||
		listeners[1].Bridge != "" || listeners[1].State != "not_ready" || *listeners[1].TCP || !*listeners[1].UDP {
		t.Fatalf("unexpected DNS listeners: %+v", listeners)
	}
	inventory, err := inventoryResult[DNSListEntry](query.report, nil)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(DNSInventory{Inventory: inventory, Listeners: listeners})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(data, &fields); err != nil {
		t.Fatal(err)
	}
	items, ok := fields["items"].([]any)
	if !ok || len(items) != 0 || fields["listeners"] == nil || fields["complete"] != true {
		t.Fatalf("unexpected inventory JSON: %s", data)
	}

	mainPID.err = errors.New("systemctl unavailable")
	listeners = query.dnsListeners(t.Context(), gateways, networks, expectCommands(t, []expectedCommand{mainPID}))
	if len(listeners) != 2 || listeners[0].State != "unknown" || listeners[0].TCP != nil || listeners[0].UDP != nil || query.report.Complete {
		t.Fatalf("failed probe lost configured listeners or reported known socket state: %+v", listeners)
	}
}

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
