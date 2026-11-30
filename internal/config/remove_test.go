package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRemoveBridgePreservesTheTargetUntilCleanupSucceeds(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "config.toml")
	resolver := filepath.Join(directory, resolverName)
	const resolverContents = "nameserver 10.201.1.1\n"
	extra := bridgeSettings{Bridge: "br-backend", Subnet: "10.201.56.0/24", Gateway: "10.201.56.1"}
	contents := validHostTOML + renderBridge(extra)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(resolver, []byte(resolverContents), 0o644); err != nil {
		t.Fatal(err)
	}
	interrupted := errors.New("cleanup interrupted")
	result, err := removeBridge(path, "br-app", 0, func(_ HostNetwork, _, _ HostNetworks) (func() error, error) {
		return func() error { return interrupted }, nil
	})
	if !errors.Is(err, interrupted) || result.BackupPath == "" || result.ResolverBackupPath == "" {
		t.Fatalf("removeBridge() = %+v, %v", result, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != contents {
		t.Fatalf("active configuration = %q, %v", data, err)
	}
	if data, err := os.ReadFile(resolver); err != nil || string(data) != resolverContents {
		t.Fatalf("resolver = %q, %v", data, err)
	}
	if _, err := removeBridge(path, "br-app", 0, func(target HostNetwork, current, remaining HostNetworks) (func() error, error) {
		if !target.Primary || len(current) != 2 || len(remaining) != 1 || remaining[0].Bridge != extra.Bridge || remaining[0].Primary {
			t.Fatalf("unexpected bridge transition: %+v, %+v, %+v", target, current, remaining)
		}
		return func() error { return nil }, nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(resolver); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("resolver should have been deleted, stat returned %v", err)
	}
	if _, err := removeBridge(path, extra.Bridge, 0, func(_ HostNetwork, _, remaining HostNetworks) (func() error, error) {
		if len(remaining) != 0 {
			t.Fatalf("remaining bridges = %+v", remaining)
		}
		return func() error { return nil }, nil
	}); err != nil {
		t.Fatal(err)
	}
	if remaining, err := loadNetworks(path, false); err != nil || len(remaining) != 0 {
		t.Fatalf("loadNetworks() = %+v, %v", remaining, err)
	}
}

func TestBridgeRemovalUsesExplicitOwner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	const owner = 1000
	extra := bridgeSettings{Bridge: "br-backend", OwnerUID: owner, Subnet: "10.201.56.0/24", Gateway: "10.201.56.1"}
	shared := bridgeSettings{Bridge: "br-shared", Subnet: "10.201.57.0/24", Gateway: "10.201.57.1"}
	contents := validHostTOML + "owner_uid = 1001\n" + renderBridge(extra) + renderBridge(shared)
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bridge := range []string{"br-app", shared.Bridge} {
		result, err := removeBridge(path, bridge, owner, func(_ HostNetwork, _, _ HostNetworks) (func() error, error) {
			t.Fatal("prepared removal of a bridge not owned by the caller")
			return nil, nil
		})
		if err == nil || result.BackupPath != "" || result.Path != "" {
			t.Fatalf("removal of bridge %q returned %+v, %v", bridge, result, err)
		}
	}
	if _, err := removeBridge(path, extra.Bridge, owner, func(target HostNetwork, _, _ HostNetworks) (func() error, error) {
		if target.OwnerUID != owner {
			t.Fatalf("owner UID = %d, want %d", target.OwnerUID, owner)
		}
		return func() error { return nil }, nil
	}); err != nil {
		t.Fatal(err)
	}
	networks, err := loadNetworks(path, false)
	if err != nil || len(networks) != 2 || networks[0].OwnerUID != 1001 || networks[1].OwnerUID != 0 {
		t.Fatalf("unexpected remaining ownership: %+v, %v", networks, err)
	}
}
