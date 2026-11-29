package network

import (
	"context"
	"fmt"
	"net"

	"github.com/caitunai/appnet/internal/config"
)

func initializeSNAT(ctx context.Context, networks config.HostNetworks, run commandRunner) error {
	if len(networks) == 0 {
		return applyNATTable(ctx, run, "appnet_snat", nil)
	}
	chain := nftChain{name: "postrouting", kind: "nat", hook: "postrouting", priority: 101}
	for _, host := range networks {
		lan := net.Interface{Name: host.LANInterface}
		if nftNeedsInterfaceIndex(lan.Name) {
			iface, err := net.InterfaceByName(lan.Name)
			if err != nil {
				return fmt.Errorf("find SNAT output interface %q: %w", lan.Name, err)
			}
			lan = *iface
		}
		rule := fmt.Sprintf("ip saddr %s counter snat to %s", host.Subnet, host.LANAddress)
		chain.rules = append(chain.rules, nftInterfaceRule("oif", lan, rule))
	}
	return applyNATTable(ctx, run, "appnet_snat", []nftChain{chain})
}
