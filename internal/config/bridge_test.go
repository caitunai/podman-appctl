package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAddBridgePreservesPrimaryConfiguration(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "config.toml")
	if err := os.WriteFile(path, []byte(validHostTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	bridge := bridgeSettings{Bridge: "br-backend", Subnet: "10.202.56.0/24", Gateway: "10.202.56.1"}
	result, err := addBridge(path, bridge)
	if err != nil {
		t.Fatal(err)
	}
	backup, err := os.ReadFile(result.BackupPath)
	if err != nil || string(backup) != validHostTOML {
		t.Fatalf("backup = %q, %v", backup, err)
	}
	resolver, err := os.ReadFile(result.ResolverPath)
	if err != nil || !strings.Contains(string(resolver), "nameserver 10.202.56.1\n") {
		t.Fatalf("resolver = %q, %v", resolver, err)
	}
	networks, err := loadNetworks(path, false)
	if err != nil || len(networks) != 2 {
		t.Fatalf("loadNetworks() = %+v, %v", networks, err)
	}
	selected, err := networks.Bridge(bridge.Bridge)
	if err != nil || selected.Subnet.String() != bridge.Subnet || selected.Gateway.Addr().String() != bridge.Gateway || selected.LANInterface != networks[0].LANInterface {
		t.Fatalf("selected bridge = %+v, %v", selected, err)
	}
	if result, err := addBridge(path, bridge); err != nil || result.BackupPath != "" || result.ResolverWritten {
		t.Fatalf("repeat addBridge() = %+v, %v", result, err)
	}
	if _, err := addBridge(path, bridgeSettings{Bridge: "br-overlap", Subnet: bridge.Subnet, Gateway: bridge.Gateway}); err == nil || !strings.Contains(err.Error(), "overlaps") {
		t.Fatalf("expected an overlap error, got %v", err)
	}
}

func TestAddBridgeExtendsInlineArray(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	contents := `bridges = [{bridge = "br-example", subnet = "10.202.55.0/24", gateway = "10.202.55.1"}]` + "\n" + validHostTOML
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := addBridge(path, bridgeSettings{Bridge: "br-backend", Subnet: "10.202.56.0/24", Gateway: "10.202.56.1"}); err != nil {
		t.Fatal(err)
	}
	networks, err := loadNetworks(path, false)
	if err != nil || len(networks) != 3 {
		t.Fatalf("loadNetworks() = %+v, %v", networks, err)
	}
	if _, err := networks.Bridge("br-example"); err != nil {
		t.Fatal(err)
	}
}

func TestAddBridgeUsesItsOwnLAN(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(validHostTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	bridge := bridgeSettings{Bridge: "br-backend", Subnet: "10.201.56.0/24", Gateway: "10.201.56.1", LANInterface: "eth1"}
	if _, err := addBridge(path, bridge); err == nil || !strings.Contains(err.Error(), "lan_address") {
		t.Fatalf("adding a bridge with only a LAN interface returned %v", err)
	}
	bridge.LANAddress = "192.168.60.20"
	if _, err := addBridge(path, bridge); err != nil {
		t.Fatal(err)
	}
	networks, err := loadNetworks(path, false)
	if err != nil || len(networks) != 2 {
		t.Fatalf("loadNetworks() = %+v, %v", networks, err)
	}
	if networks[0].LANInterface != "ens18" || networks[1].LANInterface != bridge.LANInterface || networks[1].LANAddress.String() != bridge.LANAddress {
		t.Fatalf("unexpected LAN settings: %+v", networks)
	}
}
