package cmd

import (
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
