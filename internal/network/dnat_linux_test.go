package network

import (
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/caitunai/appnet/internal/config"
)

func TestDNATRegistryRoundTrip(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	store := serviceStore{registryRoot: root}
	tcp := DNATForward{Protocol: "tcp", HostPort: 18000, Service: "appnet-http-test", ContainerPort: 8000}
	udp := DNATForward{Protocol: "udp", HostPort: 18000, Service: "dns", ContainerPort: 53, ExcludeInterfaces: []string{"eth2", "eth1", "eth2"}}
	if err := store.saveForwards(map[forwardPort]DNATForward{tcp.key(): tcp, udp.key(): udp}); err != nil {
		t.Fatal(err)
	}
	data, err := root.ReadFile(dnatFile)
	if err != nil {
		t.Fatal(err)
	}
	forwards, err := decodeForwards(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(forwards) != 2 || forwards[tcp.key()].Service != tcp.Service || forwards[udp.key()].ContainerPort != udp.ContainerPort ||
		!slices.Equal(forwards[udp.key()].ExcludeInterfaces, []string{"eth1", "eth2"}) {
		t.Fatalf("unexpected DNAT registry %s", data)
	}
	if _, err := decodeForwards(append(data, "\nunknown = true\n"...)); err == nil {
		t.Fatal("accepted an unknown DNAT field")
	}
	if err := store.saveForwards(nil); err != nil {
		t.Fatal(err)
	}
	data, err = root.ReadFile(dnatFile)
	if err != nil {
		t.Fatal(err)
	}
	if forwards, err := decodeForwards(data); err != nil || len(forwards) != 0 {
		t.Fatalf("empty DNAT registry = %v, %v", forwards, err)
	}
}

func TestDeviceBackedInterfaces(t *testing.T) {
	directory := t.TempDir()
	for _, name := range []string{"eth0", "eth1", "lo"} {
		if err := os.MkdirAll(filepath.Join(directory, name, "device"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	interfaces := []net.Interface{{Name: "eth1"}, {Name: "br-app"}, {Name: "lo", Flags: net.FlagLoopback}, {Name: "eth0"}}
	physical, err := deviceBackedInterfaces(directory, interfaces)
	if err != nil || len(physical) != 2 || physical[0].Name != "eth0" || physical[1].Name != "eth1" {
		t.Fatalf("physical interfaces = %v, %v", physical, err)
	}
}

func TestDNATRulesUsePhysicalIngressAndExclusions(t *testing.T) {
	host := testHostNetwork()
	bridge := net.Interface{Name: host.Bridge, Index: 8}
	interfaces := []dnatInterface{
		{link: net.Interface{Name: "eth0", Index: 2}, ipv4: []netip.Addr{netip.MustParseAddr("172.30.9.55")}},
		{link: net.Interface{Name: "eth1", Index: 3}, ipv4: []netip.Addr{netip.MustParseAddr("192.168.20.55")}},
	}
	entry := Registration{IPv4: netip.MustParseAddr("10.201.1.20")}
	entries := map[string]Registration{"web": entry}
	forward := DNATForward{Protocol: "tcp", HostPort: 18000, Service: "web", ContainerPort: 8000}
	forwards := map[forwardPort]DNATForward{forward.key(): forward}
	const rule = ` fib daddr type local tcp dport 18000 counter dnat to 10.201.1.20:8000`
	networks := config.HostNetworks{host}
	active := map[string]net.Interface{host.Bridge: bridge}
	plan, err := buildDNAT(networks, active, entries, forwards, interfaces)
	if err != nil {
		t.Fatal(err)
	}
	if rules := plan.chains[0].rules; len(rules) != 2 || rules[0].command != `iifname "eth0"`+rule || rules[1].command != `iifname "eth1"`+rule {
		t.Fatalf("default DNAT rules = %v, %v", rules, err)
	}
	const forwardTo = ` tcp dport 18000 counter dnat to 10.201.1.20:8000`
	if rules := plan.chains[1].rules; len(rules) != 3 || rules[0].command != `ip daddr 127.0.0.1`+forwardTo ||
		rules[1].command != `ip daddr 172.30.9.55`+forwardTo || rules[2].command != `ip daddr 192.168.20.55`+forwardTo {
		t.Fatalf("default host DNAT rules = %v", rules)
	}
	const returnSNAT = `oifname "br-app" ip saddr 127.0.0.0/8 ip daddr 10.201.1.20 tcp dport 8000 ct original ip daddr 127.0.0.1 ct original proto-dst 18000 counter snat to 10.201.1.1`
	if rules := plan.chains[2].rules; len(rules) != 1 || rules[0].command != returnSNAT {
		t.Fatalf("loopback SNAT rules = %v", rules)
	}
	guard := plan.chains[3]
	if guard.kind != "filter" || guard.hook != "prerouting" || guard.priority >= -200 || len(guard.rules) != 2 ||
		guard.rules[0].command != `iifname "br-app" ip saddr 127.0.0.0/8 drop` || guard.rules[1].command != `iifname "br-app" ip daddr 127.0.0.0/8 drop` {
		t.Fatalf("unexpected loopback guard = %+v", guard)
	}
	forward.ExcludeInterfaces = []string{"eth1"}
	forwards[forward.key()] = forward
	plan, err = buildDNAT(networks, active, entries, forwards, interfaces)
	if err != nil {
		t.Fatal(err)
	}
	if rules := plan.chains[0].rules; len(rules) != 1 || rules[0].command != `iifname "eth0"`+rule {
		t.Fatalf("DNAT rules after exclusion = %v, %v", rules, err)
	}
	if rules := plan.chains[1].rules; len(rules) != 2 || rules[0].command != `ip daddr 127.0.0.1`+forwardTo || rules[1].command != `ip daddr 172.30.9.55`+forwardTo {
		t.Fatalf("host DNAT rules after exclusion = %v", rules)
	}
	if _, err := buildDNAT(networks, active, nil, forwards, interfaces); err == nil || !strings.Contains(err.Error(), "unregistered service") {
		t.Fatalf("DNAT rules for an unregistered target returned %v", err)
	}
}

func TestWithdrawFinalDNATRule(t *testing.T) {
	commands := []expectedCommand{
		{invocation: "nft -j -a list tables ip", output: `{"nftables":[{"table":{"family":"ip","name":"appnet_dnat","handle":8}},{"table":{"family":"ip","name":"appnet_snat","handle":12}}]}`},
		{invocation: "nft -n -s -y list table ip appnet_dnat", output: "table ip appnet_dnat {\n\tcomment \"Managed by Appnet\"\n}"},
		{invocation: "nft delete table ip handle 8;"},
	}
	if err := applyNATTable(t.Context(), expectCommands(t, commands), "appnet_dnat", nil); err != nil {
		t.Fatal(err)
	}
}

func TestDNATUsesEachServicesRegisteredBridge(t *testing.T) {
	primary := testHostNetwork()
	backend := primary
	backend.Primary = false
	backend.Bridge = "br-backend"
	backend.Subnet = netip.MustParsePrefix("10.201.2.0/24")
	backend.Gateway = netip.MustParsePrefix("10.201.2.1/24")
	networks := config.HostNetworks{primary, backend}
	active := map[string]net.Interface{
		primary.Bridge: {Name: primary.Bridge, Index: 8},
		backend.Bridge: {Name: backend.Bridge, Index: 9},
	}
	entries := map[string]Registration{
		"web":     {IPv4: netip.MustParseAddr("10.201.1.20")},
		"backend": {BridgeName: backend.Bridge, IPv4: netip.MustParseAddr("10.201.2.20")},
	}
	web := DNATForward{Protocol: "tcp", HostPort: 18000, ContainerPort: 8000, Service: "web"}
	api := DNATForward{Protocol: "tcp", HostPort: 18001, ContainerPort: 8000, Service: "backend"}
	forwards := map[forwardPort]DNATForward{web.key(): web, api.key(): api}
	plan, err := buildDNAT(networks, active, entries, forwards, nil)
	if err != nil || len(plan.bridges) != 2 || len(plan.chains[2].rules) != 2 {
		t.Fatalf("DNAT plan = %+v, %v", plan, err)
	}
	for index, want := range []string{"snat to 10.201.1.1", "snat to 10.201.2.1"} {
		if rule := plan.chains[2].rules[index].command; !strings.HasSuffix(rule, want) {
			t.Errorf("postrouting rule = %q, want suffix %q", rule, want)
		}
	}
	delete(active, backend.Bridge)
	plan, err = buildDNAT(networks, active, entries, forwards, nil)
	if err != nil || len(plan.bridges) != 1 || len(plan.chains[1].rules) != 1 || !strings.Contains(plan.chains[1].rules[0].command, "18000") {
		t.Fatalf("DNAT plan with backend offline = %+v, %v", plan, err)
	}
}

func TestApplyDNATUsesIPv4Prerouting(t *testing.T) {
	const rule = `iifname "eth0" fib daddr type local tcp dport 18000 counter dnat to 10.201.1.20:8000`
	const batch = `create table ip appnet_dnat { comment "Managed by Appnet"; }; add chain ip appnet_dnat prerouting { type nat hook prerouting priority -99; policy accept; }; add rule ip appnet_dnat prerouting `
	const listedRule = `iifname "eth0" fib daddr type 2 tcp dport 18000 counter dnat to 10.201.1.20:8000`
	listing := "table ip appnet_dnat {\n\tcomment \"Managed by Appnet\"\n\tchain prerouting {\n\t\ttype nat hook prerouting priority -99; policy accept;\n\t\t" + listedRule + "\n\t}\n}"
	list := expectedCommand{invocation: "nft -n -s -y list table ip appnet_dnat", output: listing}
	chains := []nftChain{{name: "prerouting", kind: "nat", hook: "prerouting", priority: -99, rules: []nftRule{{command: rule, listing: rule}}}}
	t.Run("verify newly installed rule", func(t *testing.T) {
		commands := []expectedCommand{
			{invocation: "nft -j -a list tables ip", output: `{"nftables":[]}`},
			{invocation: "nft " + batch + rule},
			list,
		}
		if err := applyNATTable(t.Context(), expectCommands(t, commands), "appnet_dnat", chains); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("reuse an existing rule with a numeric route type", func(t *testing.T) {
		commands := []expectedCommand{
			{invocation: "nft -j -a list tables ip", output: `{"nftables":[{"table":{"family":"ip","name":"appnet_dnat","handle":8}}]}`},
			list,
		}
		if err := applyNATTable(t.Context(), expectCommands(t, commands), "appnet_dnat", chains); err != nil {
			t.Fatal(err)
		}
	})
}

func TestEnableDNATLoopbackRecordsChangedBridge(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	store := serviceStore{runtimeRoot: root}
	bridge := net.Interface{Name: "br-app", Index: 9}
	commands := []expectedCommand{
		{invocation: "sysctl -n net/ipv4/conf/br-app/route_localnet", output: "0\n"},
		{invocation: "sysctl -w net/ipv4/conf/br-app/route_localnet=1"},
	}
	if err := store.enableDNATLoopback(t.Context(), expectCommands(t, commands), bridge); err != nil {
		t.Fatal(err)
	}
	if data, err := root.ReadFile(dnatLoopbackFile); err != nil || string(data) != `{"bridge":"br-app","index":9}` {
		t.Fatalf("loopback routing state = %s, %v", data, err)
	}
}

func TestDNATDoesNotEnableLoopbackWhenFirewallSetupFails(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	store := serviceStore{runtimeRoot: root}
	plan := dnatPlan{
		bridges: []net.Interface{{Name: "br-app", Index: 9}},
		chains:  []nftChain{{name: "loopback_guard", kind: "filter", hook: "prerouting", priority: -310}},
	}
	failure := errors.New("cannot inspect firewall")
	commands := []expectedCommand{{invocation: "nft -j -a list tables ip", err: failure}}
	if err := store.applyDNAT(t.Context(), expectCommands(t, commands), plan); !errors.Is(err, failure) {
		t.Fatalf("applyDNAT() returned %v, want %v", err, failure)
	}
	if _, err := root.Lstat(dnatLoopbackFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected loopback routing state, stat error %v", err)
	}
}
