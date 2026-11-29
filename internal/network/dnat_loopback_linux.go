package network

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/caitunai/appnet/internal/atomicfile"
)

const dnatLoopbackFile = "dnat-loopback.json"

type dnatLoopbackOwner struct {
	Bridge string `json:"bridge"`
	Index  int    `json:"index"`
}

func routeLocalnetKey(bridge string) string {
	return "net/ipv4/conf/" + bridge + "/route_localnet"
}

func (store *serviceStore) restoreDNATLoopback(ctx context.Context, run commandRunner, next net.Interface) error {
	data, err := readServiceFile(store.runtimeRoot, dnatLoopbackFile)
	if err != nil || data == nil {
		return err
	}
	var owner dnatLoopbackOwner
	if err := json.Unmarshal(data, &owner, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("decode Appnet loopback routing state: %w", err)
	}
	if owner.Index <= 0 || owner.Bridge == "" {
		return errors.New("invalid Appnet loopback routing state")
	}
	if owner.Index == next.Index && owner.Bridge == next.Name {
		return nil
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return fmt.Errorf("find the previous Appnet bridge: %w", err)
	}
	for _, iface := range interfaces {
		if iface.Index == owner.Index {
			// Restore routing before withdrawing the guard. The bridge might have been renamed.
			if _, err := run(ctx, "sysctl", "-w", routeLocalnetKey(iface.Name)+"=0"); err != nil {
				return err
			}
			break
		}
	}
	if err := store.runtimeRoot.Remove(dnatLoopbackFile); err != nil {
		return fmt.Errorf("clear Appnet loopback routing state: %w", err)
	}
	return nil
}

func (store *serviceStore) enableDNATLoopback(ctx context.Context, run commandRunner, bridge net.Interface) error {
	key := routeLocalnetKey(bridge.Name)
	output, err := run(ctx, "sysctl", "-n", key)
	if err != nil {
		return err
	}
	switch value := strings.TrimSpace(string(output)); value {
	case "1":
		return nil
	case "0":
	default:
		return fmt.Errorf("unexpected %s value %q", key, value)
	}
	data, err := json.Marshal(dnatLoopbackOwner{Bridge: bridge.Name, Index: bridge.Index})
	if err != nil {
		return err
	}
	if err := atomicfile.Write(store.runtimeRoot, dnatLoopbackFile, data, 0o600, true); err != nil {
		return fmt.Errorf("save Appnet loopback routing state: %w", err)
	}
	// The caller has installed and verified the guard before enabling local routing.
	_, err = run(ctx, "sysctl", "-w", key+"=1")
	return err
}
