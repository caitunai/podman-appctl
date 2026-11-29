package network

import (
	"errors"
	"net/netip"
	"strings"
	"testing"

	"github.com/caitunai/appnet/internal/config"
)

func TestInitializeSNAT(t *testing.T) {
	const inventoryCommand = "nft -j -a list tables ip"
	const listCommand = "nft -n -s -y list table ip appnet_snat"
	const installCommand = `create table ip appnet_snat { comment "Managed by Appnet"; }; add chain ip appnet_snat postrouting { type nat hook postrouting priority 101; policy accept; }; add rule ip appnet_snat postrouting oifname "ens18" ip saddr 10.201.1.0/24 counter snat to 172.17.37.116`
	const readyTable = `table ip appnet_snat {
	comment "Managed by Appnet"

	chain postrouting {
		type nat hook postrouting priority 101; policy accept;
		oifname "ens18" ip saddr 10.201.1.0/24 counter snat to 172.17.37.116
	}
}`
	missing := expectedCommand{invocation: inventoryCommand, output: `{"nftables":[{"metainfo":{"json_schema_version":1}},{"table":{"family":"ip","name":"nat","handle":2}}]}`}
	present := expectedCommand{invocation: inventoryCommand, output: `{"nftables":[{"metainfo":{"json_schema_version":1}},{"table":{"family":"ip","name":"appnet_snat","handle":18}}]}`}
	ready := expectedCommand{invocation: listCommand, output: readyTable}
	old := expectedCommand{invocation: listCommand, output: strings.Replace(readyTable, "172.17.37.116", "172.17.37.107", 1)}
	unmanaged := expectedCommand{invocation: listCommand, output: strings.Replace(readyTable, "Managed by Appnet", "Local firewall", 1)}
	install := expectedCommand{invocation: "nft " + installCommand}
	replace := expectedCommand{invocation: "nft delete table ip handle 18; " + installCommand}
	failed := expectedCommand{invocation: replace.invocation, err: errors.New("transaction failed")}
	tests := []struct {
		name     string
		commands []expectedCommand
		want     string
	}{
		{name: "installs and verifies a dedicated table", commands: []expectedCommand{missing, install, ready}},
		{name: "skips writes when configured", commands: []expectedCommand{present, ready}},
		{name: "replaces an outdated table in one transaction", commands: []expectedCommand{present, old, replace, ready}},
		{name: "preserves an unmanaged table", commands: []expectedCommand{present, unmanaged}, want: "is not managed by Appnet"},
		{name: "reports a failed transaction", commands: []expectedCommand{present, old, failed}, want: "transaction failed"},
		{name: "reports rule drift after applying", commands: []expectedCommand{missing, install, old}, want: "does not contain the expected NAT configuration"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := initializeSNAT(t.Context(), config.HostNetworks{testHostNetwork()}, expectCommands(t, test.commands))
			if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
				t.Errorf("initializeSNAT() returned %v, want %q", err, test.want)
			}
		})
	}
	t.Run("uses each bridge LAN settings in the same table", func(t *testing.T) {
		secondary := testHostNetwork()
		secondary.Primary = false
		secondary.Bridge = "br-backend"
		secondary.Subnet = netip.MustParsePrefix("10.201.56.0/24")
		secondary.LANInterface = "eth1"
		secondary.LANAddress = netip.MustParseAddr("192.168.60.20")
		const rule = `oifname "eth1" ip saddr 10.201.56.0/24 counter snat to 192.168.60.20`
		commands := []expectedCommand{
			missing,
			{invocation: install.invocation + "; add rule ip appnet_snat postrouting " + rule},
			{invocation: listCommand, output: strings.Replace(readyTable, "\n\t}", "\n\t\t"+rule+"\n\t}", 1)},
		}
		if err := initializeSNAT(t.Context(), config.HostNetworks{testHostNetwork(), secondary}, expectCommands(t, commands)); err != nil {
			t.Fatal(err)
		}
	})
}
