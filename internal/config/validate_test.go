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
