package cmd

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigRejectsWriteFlagCombination(t *testing.T) {
	command := newConfigCommand()
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"--new", "--overwrite"})
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "new") || !strings.Contains(err.Error(), "overwrite") {
		t.Fatalf("expected an error for mutually exclusive flags, got %v", err)
	}
}

func TestConfigValidateUsesExplicitFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml.bak.test")
	if err := os.WriteFile(path, []byte("version = 2\n[host]\nbridge = \"br-app\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	command := newConfigCommand()
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"validate", path})
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "unsupported version 2") {
		t.Fatalf("expected the explicit file's version error, got %v", err)
	}
}

func TestConfigValidateReportsSuccessForBackup(t *testing.T) {
	const contents = `version = 1
[host]
bridge = "br-app"
subnet = "10.201.1.0/24"
gateway = "10.201.1.1"
lan_interface = "ens18"
lan_address = "172.17.37.116"
`
	path := filepath.Join(t.TempDir(), "config.toml.bak.test")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	command := newConfigCommand()
	var stdout, stderr bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs([]string{"validate", path})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	if want := "Configuration is valid at " + path + "\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
	if stderr.Len() != 0 {
		t.Errorf("unexpected stderr: %q", stderr.String())
	}
}
