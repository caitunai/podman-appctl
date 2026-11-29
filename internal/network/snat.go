package network

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/caitunai/appnet/internal/config"
)

const (
	snatFamily       = "ip"
	snatTableName    = "appnet_snat"
	snatTable        = snatFamily + " " + snatTableName
	snatTableComment = `comment "Managed by Appnet"`
	snatChainName    = "postrouting"
	// Run after the conventional srcnat priority (100), so existing NAT can take precedence.
	snatChain = "type nat hook postrouting priority 101; policy accept;"
)

func initializeSNAT(ctx context.Context, host config.HostNetwork, run commandRunner) error {
	output, err := run(ctx, "nft", "-j", "-a", "list", "tables", snatFamily)
	if err != nil {
		return err
	}
	var tables struct {
		Nftables []struct {
			Table struct {
				Family string `json:"family"`
				Name   string `json:"name"`
				Handle uint64 `json:"handle"`
			} `json:"table"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(output, &tables); err != nil {
		return fmt.Errorf("decode nftables table inventory: %w", err)
	}

	lan := `"` + host.LANInterface + `"`
	match, listedMatch := "oifname "+lan, "oifname "+lan
	if strings.ContainsRune(host.LANInterface, '"') || strings.HasSuffix(host.LANInterface, "*") {
		// nft's quoted strings cannot contain a quote and oifname treats a trailing * as a wildcard.
		iface, err := net.InterfaceByName(host.LANInterface)
		if err != nil {
			return fmt.Errorf("find SNAT output interface %q: %w", host.LANInterface, err)
		}
		match = "oif " + strconv.Itoa(iface.Index)
		listedMatch = "oif " + lan
	}
	rule := fmt.Sprintf("ip saddr %s counter snat to %s", host.Subnet, host.LANAddress)
	want := fmt.Sprintf("table %s { %s chain %s { %s %s %s } }", snatTable, snatTableComment, snatChainName, snatChain, listedMatch, rule)
	list := []string{"-n", "-s", "-y", "list", "table", snatFamily, snatTableName}

	var transaction strings.Builder
	for _, entry := range tables.Nftables {
		table := entry.Table
		if table.Family != snatFamily || table.Name != snatTableName {
			continue
		}
		output, err := run(ctx, "nft", list...)
		if err != nil {
			return err
		}
		current := compactSNATTable(output)
		if current == want {
			return nil
		}
		if !strings.HasPrefix(current, "table "+snatTable+" { "+snatTableComment+" ") {
			return fmt.Errorf("nftables table %s is not managed by Appnet", snatTable)
		}
		if table.Handle == 0 {
			return fmt.Errorf("nftables table %s did not report a handle", snatTable)
		}
		// Deleting by handle avoids replacing an unrelated table created after inspection.
		fmt.Fprintf(&transaction, "delete table %s handle %d; ", snatFamily, table.Handle)
		break
	}

	fmt.Fprintf(&transaction, "create table %s { %s; }; ", snatTable, snatTableComment)
	fmt.Fprintf(&transaction, "add chain %s %s { %s }; ", snatTable, snatChainName, snatChain)
	fmt.Fprintf(&transaction, "add rule %s %s %s %s", snatTable, snatChainName, match, rule)
	// nft applies the commands from one invocation as a single transaction.
	if _, err := run(ctx, "nft", transaction.String()); err != nil {
		return err
	}
	output, err = run(ctx, "nft", list...)
	if err != nil {
		return err
	}
	if compactSNATTable(output) != want {
		return fmt.Errorf("nftables table %s does not contain the expected SNAT configuration", snatTable)
	}
	return nil
}

func compactSNATTable(output []byte) string {
	var lines []string
	for line := range strings.Lines(string(output)) {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			lines = append(lines, trimmed)
		}
	}
	return strings.Join(lines, " ")
}
