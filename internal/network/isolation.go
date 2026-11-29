package network

import (
	"context"
	"errors"
	"fmt"

	"github.com/caitunai/appnet/internal/config"
)

const bridgeIsolationTable = "appnet_isolation"

func bridgeIsolationChains(networks config.HostNetworks) []nftChain {
	if len(networks) < 2 {
		return nil
	}
	chain := nftChain{name: "forward", kind: "filter", hook: "forward", priority: -10}
	for _, source := range networks {
		for _, destination := range networks {
			if source.Bridge == destination.Bridge {
				continue
			}
			// The configuration validates literal names so rules can precede bridge creation.
			input := `iifname "` + source.Bridge + `" `
			forward := input + `oifname "` + destination.Bridge + `" counter drop`
			// A source-based route can send an Appnet destination toward a LAN interface.
			redirected := input + "ip daddr " + destination.Subnet.String() + " counter drop"
			chain.rules = append(chain.rules, nftRule{command: forward, listing: forward}, nftRule{command: redirected, listing: redirected})
		}
	}
	return []nftChain{chain}
}

func initializeBridgeIsolation(ctx context.Context, networks config.HostNetworks, run commandRunner) error {
	return applyNFTTable(ctx, run, "inet", bridgeIsolationTable, bridgeIsolationChains(networks))
}

func checkBridgeIsolation(ctx context.Context, networks config.HostNetworks, run commandRunner) error {
	chains := bridgeIsolationChains(networks)
	if len(chains) == 0 {
		return nil
	}
	output, err := run(ctx, "nft", "-n", "-s", "-y", "list", "table", "inet", bridgeIsolationTable)
	if err != nil {
		return fmt.Errorf("check Appnet bridge isolation, run appnet init: %w", err)
	}
	header := "table inet " + bridgeIsolationTable + " { " + appnetNATComment + " "
	if compactNATTable(output) != expectedNFTTable(header, chains) {
		return errors.New("Appnet bridge isolation differs from the active configuration, run appnet init")
	}
	return nil
}
