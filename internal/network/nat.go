package network

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net"
	"strconv"
	"strings"
)

const appnetNATComment = `comment "Managed by Appnet"`

type nftRule struct {
	command string
	listing string
}

type nftChain struct {
	name     string
	kind     string
	hook     string
	priority int
	rules    []nftRule
}

func (chain nftChain) definition() string {
	return fmt.Sprintf("type %s hook %s priority %d; policy accept;", chain.kind, chain.hook, chain.priority)
}

func nftNeedsInterfaceIndex(name string) bool {
	// nft's quoted strings cannot contain a quote, and a trailing * in iifname or oifname is a wildcard.
	return strings.ContainsRune(name, '"') || strings.HasSuffix(name, "*")
}

func nftInterfaceRule(direction string, iface net.Interface, expression string) nftRule {
	quoted := `"` + iface.Name + `"`
	if nftNeedsInterfaceIndex(iface.Name) {
		return nftRule{
			command: direction + " " + strconv.Itoa(iface.Index) + " " + expression,
			listing: direction + " " + quoted + " " + expression,
		}
	}
	statement := direction + "name " + quoted + " " + expression
	return nftRule{command: statement, listing: statement}
}

func applyNATTable(ctx context.Context, run commandRunner, name string, chains []nftChain) error {
	return applyNFTTable(ctx, run, "ip", name, chains)
}

type nftTable struct {
	Family string `json:"family"`
	Name   string `json:"name"`
	Handle uint64 `json:"handle"`
}

func nftTables(ctx context.Context, run commandRunner, family string) ([]nftTable, error) {
	output, err := run(ctx, "nft", "-j", "-a", "list", "tables", family)
	if err != nil {
		return nil, err
	}
	var tables struct {
		Nftables []struct {
			Table nftTable `json:"table"`
		} `json:"nftables"`
	}
	if err := json.Unmarshal(output, &tables); err != nil {
		return nil, fmt.Errorf("decode nftables table inventory: %w", err)
	}
	var result []nftTable
	for _, entry := range tables.Nftables {
		if entry.Table.Family == family {
			result = append(result, entry.Table)
		}
	}
	return result, nil
}

func applyNFTTable(ctx context.Context, run commandRunner, family, name string, chains []nftChain) error {
	tables, err := nftTables(ctx, run, family)
	if err != nil {
		return err
	}
	table := family + " " + name
	header := "table " + table + " { " + appnetNATComment + " "
	expected := expectedNFTTable(header, chains)

	list := []string{"-n", "-s", "-y", "list", "table", family, name}
	var transaction strings.Builder
	for _, entry := range tables {
		if entry.Name != name {
			continue
		}
		output, err := run(ctx, "nft", list...)
		if err != nil {
			return err
		}
		current := compactNATTable(output)
		if len(chains) != 0 && current == expected {
			return nil
		}
		if !strings.HasPrefix(current, header) {
			if len(chains) == 0 {
				return nil // No Appnet rules are requested, so leave the external table in place.
			}
			return fmt.Errorf("nftables table %s is not managed by Appnet", table)
		}
		if entry.Handle == 0 {
			return fmt.Errorf("nftables table %s did not report a handle", table)
		}
		// Deleting by handle protects an unrelated table created after inspection.
		fmt.Fprintf(&transaction, "delete table %s handle %d; ", family, entry.Handle)
		break
	}
	if len(chains) == 0 {
		if transaction.Len() == 0 {
			return nil
		}
		_, err := run(ctx, "nft", strings.TrimSpace(transaction.String()))
		return err
	}
	fmt.Fprintf(&transaction, "create table %s { %s; }; ", table, appnetNATComment)
	for _, chain := range chains {
		fmt.Fprintf(&transaction, "add chain %s %s { %s }; ", table, chain.name, chain.definition())
		for _, rule := range chain.rules {
			fmt.Fprintf(&transaction, "add rule %s %s %s; ", table, chain.name, rule.command)
		}
	}
	// One nft invocation applies the complete replacement as a transaction.
	if _, err := run(ctx, "nft", strings.TrimSuffix(transaction.String(), "; ")); err != nil {
		return err
	}
	output, err := run(ctx, "nft", list...)
	if err != nil {
		return err
	}
	if compactNATTable(output) != expected {
		if family != "ip" {
			return fmt.Errorf("nftables table %s does not contain the expected configuration", table)
		}
		return fmt.Errorf("nftables table %s does not contain the expected NAT configuration", table)
	}
	return nil
}

func expectedNFTTable(header string, chains []nftChain) string {
	var expected strings.Builder
	expected.WriteString(header)
	for _, chain := range chains {
		fmt.Fprintf(&expected, "chain %s { %s", chain.name, chain.definition())
		for _, rule := range chain.rules {
			fmt.Fprintf(&expected, " %s", rule.listing)
		}
		expected.WriteString(" } ")
	}
	expected.WriteByte('}')
	return expected.String()
}

func compactNATTable(output []byte) string {
	var lines []string
	for line := range strings.Lines(string(output)) {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			// nft -n can print the local route type (RTN_LOCAL) as 2.
			lines = append(lines, strings.ReplaceAll(trimmed, " fib daddr type 2 ", " fib daddr type local "))
		}
	}
	return strings.Join(lines, " ")
}
