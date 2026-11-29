package network

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestStatusReadsAnEmptyRegistryWithoutCreatingDirectories(t *testing.T) {
	base := t.TempDir()
	registry, runtime := filepath.Join(base, "registry"), filepath.Join(base, "runtime")
	store, err := openStatusStore(registry, runtime)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	if len(store.entries) != 0 || len(store.attachments) != 0 {
		t.Fatalf("unexpected registry: %+v", store)
	}
	for _, path := range []string{registry, runtime} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("stat %s returned %v, want no directory", path, err)
		}
	}
}

func TestStatusProjectServiceOrder(t *testing.T) {
	entries := map[string]Registration{"worker": {Project: "api"}, "web": {Project: "api"}, "alpha": {Project: "store"}}
	for _, test := range []struct {
		filter StatusFilter
		want   []string
	}{
		{StatusFilter{}, []string{"web", "worker", "alpha"}},
		{StatusFilter{Project: "api"}, []string{"web", "worker"}},
		{StatusFilter{Service: "worker"}, []string{"worker"}},
		{StatusFilter{Project: "absent"}, nil},
	} {
		if got := selectStatusServices(entries, test.filter); !slices.Equal(got, test.want) {
			t.Errorf("selectStatusServices(%+v) = %v, want %v", test.filter, got, test.want)
		}
	}
}

func TestStatusDistinguishesIPv4ListenersFromLoopbackAndIPv6(t *testing.T) {
	const listing = `udp UNCONN 0 0 192.0.2.4:8000 0.0.0.0:*
tcp LISTEN 0 4096 127.0.0.1:8001 0.0.0.0:*
tcp LISTEN 0 4096 [::]:8002 [::]:*
tcp LISTEN 0 4096 0.0.0.0:8003 0.0.0.0:*
tcp LISTEN 0 4096 0.0.0.0:8003 0.0.0.0:*
`
	sockets, err := parseStatusSockets([]byte(listing))
	if err != nil || sockets.State != "available" || len(sockets.Items) != 4 {
		t.Fatalf("parseStatusSockets() = %+v, %v", sockets, err)
	}
	address := netip.MustParseAddr("192.0.2.4")
	for _, test := range []struct {
		port     uint16
		protocol string
		want     string
	}{
		{8000, "udp", "listening"},
		{8001, "tcp", "not_listening"},
		{8002, "tcp", "unknown"},
		{8003, "tcp", "listening"},
	} {
		forward := DNATForward{Protocol: test.protocol, ContainerPort: test.port}
		if got := statusTargetListener(forward, address, sockets); got != test.want {
			t.Errorf("target listener for %s:%d = %q, want %q", test.protocol, test.port, got, test.want)
		}
	}
}

func TestStatusChecksRulesInTheirExpectedChain(t *testing.T) {
	const header = `table ip appnet_dnat { comment "Managed by Appnet" `
	const rule = `iifname "eth0" fib daddr type local tcp dport 18000 counter dnat to 10.201.55.20:8000`
	const output = `table ip appnet_dnat {
	comment "Managed by Appnet"
	chain prerouting {
		type nat hook prerouting priority -99; policy accept;
		iifname "eth0" fib daddr type 2 tcp dport 18000 counter dnat to 10.201.55.20:8000
	}
}
`
	table := statusNFTTable{known: true, present: true, header: header, listing: compactNATTable([]byte(output)), chains: statusNFTChains([]byte(output))}
	expected := []nftChain{{name: "prerouting", kind: "nat", hook: "prerouting", priority: -99, rules: []nftRule{{listing: rule}}}}
	if state := table.status(expected); state != "ready" {
		t.Fatalf("table status = %q", state)
	}
	if state := table.ruleStatus(expected); state != "installed" {
		t.Fatalf("mapping status = %q", state)
	}
	expected[0].name = "output"
	if state := table.ruleStatus(expected); state != "drifted" {
		t.Fatalf("status of a rule in the wrong chain = %q", state)
	}
}
