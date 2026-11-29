package network

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"

	"github.com/caitunai/appnet/internal/config"
)

// Initialize prepares Appnet networking and the applicable DNS listeners.
func Initialize(ctx context.Context, log io.Writer, bridge string) error {
	if os.Geteuid() != 0 {
		return errors.New("initializing the host network requires root")
	}
	// Serialize initialization with other host updates, including attachment and DNAT.
	store, err := openServiceStore(registryDirectory, runtimeDirectory)
	if err != nil {
		return err
	}
	defer store.close()
	networks, err := config.LoadNetworks()
	if err != nil {
		return err
	}
	selected, err := selectBridges(networks, bridge)
	if err != nil {
		return err
	}
	if err := store.checkRegisteredBridges(networks); err != nil {
		return err
	}
	run := loggedCommands(log)
	if len(networks) > 1 {
		state, err := inspectHost(ctx, run)
		if err != nil {
			return err
		}
		for _, host := range networks {
			if _, err := state.assess(host); err != nil {
				return fmt.Errorf("check bridge %q before configuring isolation: %w", host.Bridge, err)
			}
		}
	}
	if err := initializeBridgeIsolation(ctx, networks, run); err != nil {
		return fmt.Errorf("configure Appnet bridge isolation: %w", err)
	}
	for _, host := range selected {
		if err := initialize(ctx, host, run); err != nil {
			return fmt.Errorf("initialize bridge %q: %w", host.Bridge, err)
		}
	}
	if err := initializeSNAT(ctx, networks, run); err != nil {
		return fmt.Errorf("configure Appnet IPv4 SNAT: %w", err)
	}
	if err := store.initializeDNAT(ctx, networks, run); err != nil {
		return fmt.Errorf("restore Appnet IPv4 DNAT: %w", err)
	}
	if err := store.pruneServiceHosts(); err != nil {
		return fmt.Errorf("prune stale Appnet records in /etc/hosts: %w", err)
	}
	usesStub, err := usesResolvedStub("/etc/resolv.conf", "/run/systemd/resolve/stub-resolv.conf")
	if err != nil || !usesStub {
		return err
	}
	gateways := make([]netip.Addr, 0, len(networks))
	for _, host := range networks {
		gateways = append(gateways, host.Gateway.Addr())
	}
	if err := initializeResolvedDNS(ctx, gateways, "/etc/systemd/resolved.conf.d", run); err != nil {
		return fmt.Errorf("configure systemd-resolved DNS: %w", err)
	}
	return nil
}
