package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validHostTOML = `version = 1
[host]
bridge = "br-app"
subnet = "10.201.1.0/24"
gateway = "10.201.1.1"
lan_interface = "ens18"
lan_address = "172.17.37.116"
`

func TestValidateRejectsCandidateFromDelegatedSudo(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires a root process to simulate delegated sudo")
	}
	t.Setenv("SUDO_UID", "1000")
	if err := Validate(filepath.Join(t.TempDir(), "candidate.toml")); err == nil || !strings.Contains(err.Error(), "without sudo") {
		t.Fatalf("expected delegated validation to be rejected before opening the file, got %v", err)
	}
}

func TestValidateHostFile(t *testing.T) {
	tests := []struct {
		name     string
		contents string
		want     string
	}{
		{"valid backup", validHostTOML, ""},
		{"malformed TOML", validHostTOML + "[", "read TOML"},
		{"unsupported version", strings.Replace(validHostTOML, "version = 1", "version = 2", 1), "unsupported version 2"},
		{"wrong version type", strings.Replace(validHostTOML, "version = 1", `version = "1"`, 1), "version is required and must be an integer"},
		{"old service table", validHostTOML + "[services]\n", `unknown field "services"`},
		{"unknown host field", validHostTOML + `old_setting = "value"`, "old_setting"},
		{"non-string interface", strings.Replace(validHostTOML, `"ens18"`, "18", 1), "host.lan_interface must be a string"},
		{"bridge name template", strings.Replace(validHostTOML, `"br-app"`, `"br-%d"`, 1), "host.bridge must be a fixed name"},
		{"bridge group cannot be zero", validHostTOML + "bridge_group = 0\n", "host.bridge_group must be between"},
		{"veth group out of range", validHostTOML + "veth_group = 2147483648\n", "host.veth_group must be between"},
		{"veth group must be integer", validHostTOML + `veth_group = "32"`, "host.veth_group must be an integer"},
		{"invalid veth prefix", validHostTOML + `veth_prefix = "eth0"`, "host.veth_prefix must contain"},
		{"gateway is broadcast", strings.Replace(validHostTOML, `"10.201.1.1"`, `"10.201.1.255"`, 1), "usable address inside host.subnet"},
		{"LAN address overlaps", strings.Replace(validHostTOML, `"172.17.37.116"`, `"10.201.1.20"`, 1), "host.lan_address must be outside host.subnet"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Backup filenames do not end in .toml and use the same decoder.
			path := filepath.Join(t.TempDir(), "config.toml.bak.test")
			if err := os.WriteFile(path, []byte(test.contents), 0o600); err != nil {
				t.Fatal(err)
			}
			err := Validate(path)
			if test.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Validate returned %v, want an error containing %q", err, test.want)
			}
		})
	}
}

func TestLoadHostInterfaceSettings(t *testing.T) {
	fields := hostSettings{
		Subnet:       "10.201.1.0/24",
		Gateway:      "10.201.1.1",
		LANInterface: "ens18",
		LANAddress:   "172.17.37.116",
	}
	generated, _ := renderTemplate(fields)
	tests := []struct {
		name        string
		contents    string
		bridgeGroup uint32
		vethGroup   uint32
		vethPrefix  string
	}{
		{"legacy file", validHostTOML, 1095782478, 1095782486, "ap"},
		{"generated template", string(generated), 1095782478, 1095782486, "ap"},
		{"configured values", validHostTOML + "bridge_group = 3200\nveth_group = 3201\nveth_prefix = \"V2\"\n", 3200, 3201, "V2"},
		{"single override", validHostTOML + "veth_group = 3201\n", 1095782478, 3201, "ap"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(test.contents), 0o600); err != nil {
				t.Fatal(err)
			}
			host, err := loadHost(path, false)
			if err != nil {
				t.Fatal(err)
			}
			if host.BridgeGroup != test.bridgeGroup || host.VethGroup != test.vethGroup || host.VethPrefix != test.vethPrefix {
				t.Fatalf("interface settings = %d, %d, %q, want %d, %d, %q",
					host.BridgeGroup, host.VethGroup, host.VethPrefix, test.bridgeGroup, test.vethGroup, test.vethPrefix)
			}
		})
	}
}

func TestActiveConfigurationRejectsSymlink(t *testing.T) {
	directory := t.TempDir()
	candidate := filepath.Join(directory, "candidate.toml")
	if err := os.WriteFile(candidate, []byte(validHostTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "config.toml")
	if err := os.Symlink(candidate, path); err != nil {
		t.Fatal(err)
	}
	if err := Validate(path); err != nil {
		t.Fatalf("read-only validation failed: %v", err)
	}
	if _, err := loadHost(path, true); err == nil {
		t.Fatal("active loader accepted a symbolic link")
	}
}

func TestValidateListsMissingTemplateFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, defaultTemplate, 0o600); err != nil {
		t.Fatal(err)
	}
	err := Validate(path)
	for _, field := range []string{"subnet", "gateway", "lan_interface", "lan_address"} {
		if err == nil || !strings.Contains(err.Error(), "host."+field+" is required") {
			t.Errorf("Validate returned %v, want a required-field error for host.%s", err, field)
		}
	}
}
