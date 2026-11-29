package network

import (
	"context"
	"fmt"
	"net"

	"github.com/caitunai/appnet/internal/config"
)

func initializeSNAT(ctx context.Context, networks config.HostNetworks, run commandRunner) error {
	chains, err := snatChains(networks)
	if err != nil {
		return err
	}
	return applyNATTable(ctx, run, "appnet_snat", chains)
}

func snatChains(networks config.HostNetworks) ([]nftChain, error) {
	if len(networks) == 0 {
		return nil, nil
	}
	chain := nftChain{name: "postrouting", kind: "nat", hook: "postrouting", priority: 101}
	for _, host := range networks {
		lan := net.Interface{Name: host.LANInterface}
		if nftNeedsInterfaceIndex(lan.Name) {
			iface, err := net.InterfaceByName(lan.Name)
			if err != nil {
				return nil, fmt.Errorf("find SNAT output interface %q: %w", lan.Name, err)
			}
			lan = *iface
		}
		rule := fmt.Sprintf("ip saddr %s counter snat to %s", host.Subnet, host.LANAddress)
		chain.rules = append(chain.rules, nftInterfaceRule("oif", lan, rule))
	}
	return []nftChain{chain}, nil
}
