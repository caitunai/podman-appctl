package network

import (
	"context"
	"fmt"
	"net"

	"github.com/caitunai/appnet/internal/config"
)

func initializeSNAT(ctx context.Context, host config.HostNetwork, run commandRunner) error {
	lan := net.Interface{Name: host.LANInterface}
	if nftNeedsInterfaceIndex(lan.Name) {
		iface, err := net.InterfaceByName(lan.Name)
		if err != nil {
			return fmt.Errorf("find SNAT output interface %q: %w", host.LANInterface, err)
		}
		lan = *iface
	}
	rule := fmt.Sprintf("ip saddr %s counter snat to %s", host.Subnet, host.LANAddress)
	return applyNATTable(ctx, run, "appnet_snat", []nftChain{{
		name: "postrouting", kind: "nat", hook: "postrouting", priority: 101,
		rules: []nftRule{nftInterfaceRule("oif", lan, rule)},
	}})
}
