package network

import (
	"net/netip"
	"testing"

	"github.com/caitunai/appnet/internal/config"
)

func TestBridgeIsolationOnlyBlocksForwardingBetweenAppnetBridges(t *testing.T) {
	networks := config.HostNetworks{
		{Bridge: "br-app", Subnet: netip.MustParsePrefix("10.201.55.0/24")},
		{Bridge: "br-backend", Subnet: netip.MustParsePrefix("10.201.56.0/24")},
	}
	chains := bridgeIsolationChains(networks)
	if len(chains) != 1 || chains[0].hook != "forward" || len(chains[0].rules) != 4 {
		t.Fatalf("isolation chains = %+v", chains)
	}
	for index, want := range []string{
		`iifname "br-app" oifname "br-backend" counter drop`,
		`iifname "br-app" ip daddr 10.201.56.0/24 counter drop`,
		`iifname "br-backend" oifname "br-app" counter drop`,
		`iifname "br-backend" ip daddr 10.201.55.0/24 counter drop`,
	} {
		if got := chains[0].rules[index].command; got != want {
			t.Errorf("isolation rule %d = %q, want %q", index, got, want)
		}
	}
	if chains := bridgeIsolationChains(networks[:1]); len(chains) != 0 {
		t.Fatalf("single-bridge isolation chains = %+v", chains)
	}
}
