package network

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/caitunai/appnet/internal/config"
)

const (
	lanLink     = `{"ifname":"ens18","flags":["UP","LOWER_UP"],"addr_info":[{"family":"inet","local":"172.17.37.116","prefixlen":24}]}`
	bridgeDown  = `{"ifname":"br-app","group":"1095782478","flags":["BROADCAST"],"linkinfo":{"info_kind":"bridge"},"addr_info":[]}`
	bridgeReady = `{"ifname":"br-app","group":"1095782478","flags":["NO-CARRIER","UP"],"linkinfo":{"info_kind":"bridge"},"addr_info":[{"family":"inet","local":"10.201.1.1","prefixlen":24}]}`

	baseRoutes   = `[{"dst":"default","gateway":"172.17.37.1","dev":"ens18"},{"dst":"172.17.37.0/24","dev":"ens18","protocol":"kernel","scope":"link"}]`
	bridgeRoutes = `[
		{"dst":"default","gateway":"172.17.37.1","dev":"ens18"},
		{"dst":"10.201.1.0/24","dev":"br-app","protocol":"kernel","scope":"link","flags":["linkdown"]},
		{"type":"local","dst":"10.201.1.1","dev":"br-app","table":"local","protocol":"kernel","scope":"host"},
		{"type":"broadcast","dst":"10.201.1.255","dev":"br-app","table":"local","protocol":"kernel","scope":"link"}
	]`
)

type expectedCommand struct {
	invocation string
	output     string
	err        error
}

func expectInspection(links, routes, forwarding string) []expectedCommand {
	return []expectedCommand{
		{invocation: "ip -j -N -d address show", output: links},
		{invocation: "ip -j -4 route show table all", output: routes},
		{invocation: "sysctl -n net.ipv4.ip_forward", output: forwarding + "\n"},
	}
}

func testHostNetwork() config.HostNetwork {
	return config.HostNetwork{
		Primary:      true,
		Bridge:       "br-app",
		BridgeGroup:  config.DefaultBridgeGroup,
		Subnet:       netip.MustParsePrefix("10.201.1.0/24"),
		Gateway:      netip.MustParsePrefix("10.201.1.1/24"),
		LANInterface: "ens18",
		LANAddress:   netip.MustParseAddr("172.17.37.116"),
	}
}

func expectCommands(t *testing.T, pending []expectedCommand) commandRunner {
	t.Helper()
	t.Cleanup(func() {
		if len(pending) != 0 {
			t.Errorf("%d expected commands were skipped, first: %s", len(pending), pending[0].invocation)
		}
	})
	return func(_ context.Context, name string, args ...string) ([]byte, error) {
		invocation := strings.Join(append([]string{name}, args...), " ")
		if len(pending) == 0 {
			t.Fatalf("unexpected command: %s", invocation)
		}
		expected := pending[0]
		pending = pending[1:]
		if invocation != expected.invocation {
			t.Fatalf("command = %q, want %q", invocation, expected.invocation)
		}
		return []byte(expected.output), expected.err
	}
}

func TestInitializeHostNetwork(t *testing.T) {
	host := testHostNetwork()
	linkAdd := expectedCommand{invocation: "ip link add name br-app group 1095782478 type bridge"}
	addressAdd := expectedCommand{invocation: "ip -4 address add 10.201.1.1/24 broadcast + dev br-app"}
	linkUp := expectedCommand{invocation: "ip link set dev br-app up"}
	forward := expectedCommand{invocation: "sysctl -w net.ipv4.ip_forward=1"}
	initial := expectInspection("["+lanLink+"]", baseRoutes, "0")
	ready := expectInspection("["+lanLink+","+bridgeReady+"]", bridgeRoutes, "1")
	writeErr := errors.New("permission denied")
	tests := []struct {
		name     string
		commands []expectedCommand
		want     string
	}{
		{
			name:     "creates the bridge and verifies readiness",
			commands: append(append(slices.Clone(initial), linkAdd, addressAdd, linkUp, forward), ready...),
		},
		{
			name:     "repeat is read-only even when the bridge has no carrier",
			commands: ready,
		},
		{
			name:     "retries after an interruption immediately following creation",
			commands: append(append(expectInspection("["+lanLink+","+bridgeDown+"]", baseRoutes, "0"), addressAdd, linkUp, forward), ready...),
		},
		{
			name:     "stops changes when a command fails",
			commands: append(slices.Clone(initial), linkAdd, expectedCommand{invocation: addressAdd.invocation, err: writeErr}),
			want:     writeErr.Error(),
		},
		{
			name:     "refuses an unmanaged bridge with the configured name",
			commands: expectInspection("["+lanLink+","+strings.Replace(bridgeDown, "1095782478", "0", 1)+"]", baseRoutes, "0"),
			want:     "standalone Appnet bridge",
		},
		{
			name:     "checks overlapping routes including from a different table",
			commands: expectInspection("["+lanLink+"]", `[{"dst":"10.201.1.128/25","dev":"wg0","table":"100"}]`, "0"),
			want:     "overlaps IPv4 route 10.201.1.128/25",
		},
		{
			name:     "reports when an addressed and enabled bridge has no connected route",
			commands: expectInspection("["+lanLink+","+bridgeReady+"]", baseRoutes, "1"),
			want:     "missing connected route",
		},
		{
			name:     "does not report success if forwarding is still off after writes",
			commands: append(append(slices.Clone(initial), linkAdd, addressAdd, linkUp, forward), expectInspection("["+lanLink+","+bridgeReady+"]", bridgeRoutes, "0")...),
			want:     "verify host network: host network is not ready: net.ipv4.ip_forward is 0, expected 1",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := initialize(t.Context(), host, expectCommands(t, test.commands))
			switch {
			case test.want == "" && err != nil:
				t.Errorf("initialize returned %v, want success", err)
			case test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)):
				t.Errorf("initialize returned %v, want %q", err, test.want)
			}
		})
	}
}

func TestInitializeWithConfiguredBridgeGroup(t *testing.T) {
	host := testHostNetwork()
	host.BridgeGroup = 3200
	commands := expectInspection("["+lanLink+"]", baseRoutes, "1")
	commands = append(commands,
		expectedCommand{invocation: "ip link add name br-app group 3200 type bridge"},
		expectedCommand{invocation: "ip -4 address add 10.201.1.1/24 broadcast + dev br-app"},
		expectedCommand{invocation: "ip link set dev br-app up"},
	)
	ready := strings.Replace(bridgeReady, "1095782478", "3200", 1)
	commands = append(commands, expectInspection("["+lanLink+","+ready+"]", bridgeRoutes, "1")...)
	if err := initialize(t.Context(), host, expectCommands(t, commands)); err != nil {
		t.Fatal(err)
	}
}
