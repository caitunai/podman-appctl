package network

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"github.com/caitunai/appnet/internal/config"
	"github.com/caitunai/appnet/internal/identity"
)

// ApplyDNATBatch validates and installs an authorized batch of IPv4 port mapping changes.
func ApplyDNATBatch(ctx context.Context, log io.Writer, batch DNATBatch) (DNATBatchResult, error) {
	caller, err := identity.PrivilegedUID()
	if err != nil {
		return DNATBatchResult{}, err
	}
	store, err := openServiceStore(registryDirectory, runtimeDirectory)
	if err != nil {
		return DNATBatchResult{}, err
	}
	defer store.close()

	current, err := store.loadForwards()
	if err != nil {
		return DNATBatchResult{}, err
	}
	pending, err := store.loadDNATFile(dnatPendingFile)
	if err != nil {
		return DNATBatchResult{}, err
	}
	preflight := DNATBatchResult{Version: 1, Rejected: pending == nil}
	next, result, err := planDNATBatch(caller, store.entries, current, batch)
	if err != nil {
		return preflight, err
	}
	if pending != nil && !maps.EqualFunc(pending, next, sameDNATForward) {
		return DNATBatchResult{}, errDNATPending
	}
	var networks config.HostNetworks
	if len(next) != 0 {
		networks, err = config.LoadNetworks()
		if err != nil {
			return preflight, err
		}
	}
	run := loggedCommands(log)
	if err := checkDelegatedDNATPorts(ctx, run, caller, current, next); err != nil {
		return preflight, err
	}
	plan, err := resolveDNATUpdate(ctx, run, networks, store.entries, next, batch.Add)
	if err != nil {
		return preflight, err
	}
	if pending == nil {
		if result.Added == 0 && result.Updated == 0 && result.Removed == 0 {
			if err := store.lock.Sync(); err != nil {
				return DNATBatchResult{}, fmt.Errorf("sync the DNAT registry: %w", err)
			}
			return result, store.applyDNAT(ctx, run, plan)
		}
		if err := store.saveDNATFile(dnatPendingFile, next); err != nil {
			return DNATBatchResult{}, err
		}
	}
	return result, store.finishDNATBatch(ctx, run, plan)
}

func checkDelegatedDNATPorts(ctx context.Context, run commandRunner, caller uint32, current, desired map[forwardPort]DNATForward) error {
	if caller == 0 {
		return nil
	}
	changed := make(map[forwardPort]struct{})
	for port, forward := range desired {
		if existing, found := current[port]; found && sameDNATForward(existing, forward) {
			continue
		}
		if port.port < 1024 {
			return identity.AdministratorRequired(fmt.Sprintf("publishing privileged host port %s", port))
		}
		changed[port] = struct{}{}
	}
	if len(changed) == 0 {
		return nil
	}
	output, err := run(ctx, "ss", "-H", "-lntu")
	if err != nil {
		return fmt.Errorf("check host port availability: %w", err)
	}
	sockets, err := parseStatusSockets(output)
	if err != nil {
		return fmt.Errorf("check host port availability: %w", err)
	}
	for _, socket := range sockets.Items {
		key := forwardPort{protocol: socket.Protocol, port: socket.Port}
		if _, conflict := changed[key]; conflict {
			return fmt.Errorf("host port %s is already in use by a host listener", key)
		}
	}
	return nil
}

func resolveDNATUpdate(ctx context.Context, run commandRunner, networks config.HostNetworks, entries map[string]Registration, next map[forwardPort]DNATForward, additions []DNATForward) (dnatPlan, error) {
	required := make(map[string]struct{})
	for _, forward := range additions {
		entry, registered := entries[forward.Service]
		if !registered {
			return dnatPlan{}, fmt.Errorf("DNAT target %q is not registered", forward.Service)
		}
		host, err := networks.Bridge(entry.BridgeName)
		if err != nil {
			return dnatPlan{}, fmt.Errorf("DNAT target %q: %w", forward.Service, err)
		}
		required[host.Bridge] = struct{}{}
	}
	if len(required) != 0 {
		if err := checkBridgeIsolation(ctx, networks, run); err != nil {
			return dnatPlan{}, err
		}
	}
	return resolveDNAT(ctx, run, networks, entries, next, slices.Sorted(maps.Keys(required))...)
}

func (store *serviceStore) finishDNATBatch(ctx context.Context, run commandRunner, plan dnatPlan) error {
	// Persist the directory entry for the pending snapshot before changing live rules.
	if err := store.lock.Sync(); err != nil {
		return fmt.Errorf("%w: sync the pending registry: %w", errDNATPending, err)
	}
	if err := store.applyDNAT(ctx, run, plan); err != nil {
		return fmt.Errorf("%w: %w", errDNATPending, err)
	}
	if err := store.registryRoot.Rename(dnatPendingFile, dnatFile); err != nil {
		return fmt.Errorf("%w: commit the registry: %w", errDNATPending, err)
	}
	if err := store.lock.Sync(); err != nil {
		return fmt.Errorf("DNAT rules applied and registry published, but registry sync failed; retry appnet dnat apply: %w", err)
	}
	return nil
}

func planDNATBatch(caller uint32, entries map[string]Registration, current map[forwardPort]DNATForward, batch DNATBatch) (map[forwardPort]DNATForward, DNATBatchResult, error) {
	if len(batch.Add) == 0 && len(batch.Remove) == 0 {
		return nil, DNATBatchResult{}, errors.New("DNAT batch requires at least one --add or --remove mapping")
	}
	additions, err := authorizedDNATForwards(caller, entries, batch.Add)
	if err != nil {
		return nil, DNATBatchResult{}, fmt.Errorf("DNAT additions: %w", err)
	}
	removals, err := authorizedDNATForwards(caller, entries, batch.Remove)
	if err != nil {
		return nil, DNATBatchResult{}, fmt.Errorf("DNAT removals: %w", err)
	}
	next := make(map[forwardPort]DNATForward, len(current))
	maps.Copy(next, current)
	result := DNATBatchResult{Version: 1}
	for port, expected := range removals {
		previous, exists := current[port]
		desired, replacing := additions[port]
		switch {
		case exists && sameDNATForward(previous, expected):
			delete(next, port)
			if !replacing {
				result.Removed++
			}
		case exists && replacing && sameDNATForward(previous, desired):
			// A replacement that already reached the desired mapping can be retried.
		case !exists && !replacing:
			// An already absent removal can be retried.
		default:
			return nil, DNATBatchResult{}, fmt.Errorf("host port %s does not match the expected mapping to %q port %d", port, expected.Service, expected.ContainerPort)
		}
	}
	for port, desired := range additions {
		if previous, exists := next[port]; exists && !sameDNATForward(previous, desired) {
			return nil, DNATBatchResult{}, fmt.Errorf("host port %s is already registered; supply the exact old mapping with --remove to replace it", port)
		}
		next[port] = desired
		if previous, exists := current[port]; !exists {
			result.Added++
		} else if !sameDNATForward(previous, desired) {
			result.Updated++
		}
	}
	return next, result, nil
}

func authorizedDNATForwards(caller uint32, entries map[string]Registration, values []DNATForward) (map[forwardPort]DNATForward, error) {
	forwards := make(map[forwardPort]DNATForward, len(values))
	for _, forward := range values {
		if err := forward.validate(); err != nil {
			return nil, fmt.Errorf("mapping %s: %w", forward.key(), err)
		}
		port := forward.key()
		if _, exists := forwards[port]; exists {
			return nil, fmt.Errorf("duplicate host port %s", port)
		}
		entry, registered := entries[forward.Service]
		if !registered {
			return nil, fmt.Errorf("mapping %s refers to unregistered service %q", port, forward.Service)
		}
		if err := authorizeService(caller, forward.Service, entry); err != nil {
			return nil, err
		}
		forwards[port] = forward
	}
	return forwards, nil
}

func sameDNATForward(a, b DNATForward) bool {
	return a.key() == b.key() && a.Service == b.Service && a.ContainerPort == b.ContainerPort &&
		slices.Equal(a.ExcludeInterfaces, b.ExcludeInterfaces)
}
