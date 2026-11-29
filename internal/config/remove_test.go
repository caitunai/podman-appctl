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
	result, err := removeBridge(path, "br-app", func(_ HostNetwork, _, _ HostNetworks) error { return interrupted })
	if !errors.Is(err, interrupted) || result.BackupPath == "" || result.ResolverBackupPath == "" {
		t.Fatalf("removeBridge() = %+v, %v", result, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != contents {
		t.Fatalf("active configuration = %q, %v", data, err)
	}
	if data, err := os.ReadFile(resolver); err != nil || string(data) != resolverContents {
		t.Fatalf("resolver = %q, %v", data, err)
	}
	if _, err := removeBridge(path, "br-app", func(target HostNetwork, current, remaining HostNetworks) error {
		if !target.Primary || len(current) != 2 || len(remaining) != 1 || remaining[0].Bridge != extra.Bridge || remaining[0].Primary {
			t.Fatalf("unexpected bridge transition: %+v, %+v, %+v", target, current, remaining)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(resolver); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("resolver should have been deleted, stat returned %v", err)
	}
	if _, err := removeBridge(path, extra.Bridge, func(_ HostNetwork, _, remaining HostNetworks) error {
		if len(remaining) != 0 {
			t.Fatalf("remaining bridges = %+v", remaining)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if remaining, err := loadNetworks(path, false); err != nil || len(remaining) != 0 {
		t.Fatalf("loadNetworks() = %+v, %v", remaining, err)
	}
}
