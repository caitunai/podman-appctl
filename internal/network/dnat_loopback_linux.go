package network

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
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

func (store *serviceStore) loadDNATLoopback() ([]dnatLoopbackOwner, error) {
	data, err := readServiceFile(store.runtimeRoot, dnatLoopbackFile)
	if err != nil || data == nil {
		return nil, err
	}
	var owners []dnatLoopbackOwner
	if bytes.HasPrefix(bytes.TrimSpace(data), []byte("[")) {
		err = json.Unmarshal(data, &owners, json.RejectUnknownMembers(true))
	} else {
		var owner dnatLoopbackOwner
		err = json.Unmarshal(data, &owner, json.RejectUnknownMembers(true))
		owners = []dnatLoopbackOwner{owner}
	}
	if err != nil {
		return nil, fmt.Errorf("decode Appnet loopback routing state: %w", err)
	}
	for _, owner := range owners {
		if owner.Index <= 0 || owner.Bridge == "" {
			return nil, errors.New("invalid Appnet loopback routing state")
		}
	}
	return owners, nil
}

func (store *serviceStore) saveDNATLoopback(owners []dnatLoopbackOwner) error {
	if len(owners) == 0 {
		if err := store.runtimeRoot.Remove(dnatLoopbackFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("clear Appnet loopback routing state: %w", err)
		}
		return nil
	}
	var value any = owners
	if len(owners) == 1 {
		value = owners[0]
	}
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	if err := atomicfile.Write(store.runtimeRoot, dnatLoopbackFile, data, 0o600, true); err != nil {
		return fmt.Errorf("save Appnet loopback routing state: %w", err)
	}
	return nil
}

func (store *serviceStore) restoreDNATLoopback(ctx context.Context, run commandRunner, next []net.Interface) error {
	owners, err := store.loadDNATLoopback()
	if err != nil || len(owners) == 0 {
		return err
	}
	var remaining []dnatLoopbackOwner
	var interfaces []net.Interface
	for _, owner := range owners {
		if slices.ContainsFunc(next, func(iface net.Interface) bool { return iface.Index == owner.Index && iface.Name == owner.Bridge }) {
			remaining = append(remaining, owner)
			continue
		}
		if interfaces == nil {
			interfaces, err = net.Interfaces()
			if err != nil {
				return fmt.Errorf("find the previous Appnet bridges: %w", err)
			}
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
	}
	if len(remaining) != len(owners) {
		return store.saveDNATLoopback(remaining)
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
	owners, err := store.loadDNATLoopback()
	if err != nil {
		return err
	}
	owner := dnatLoopbackOwner{Bridge: bridge.Name, Index: bridge.Index}
	if !slices.Contains(owners, owner) {
		if err := store.saveDNATLoopback(append(owners, owner)); err != nil {
			return err
		}
	}
	// The caller has installed and verified the guard before enabling local routing.
	_, err = run(ctx, "sysctl", "-w", key+"=1")
	return err
}
