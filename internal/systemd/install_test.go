package systemd

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallHostUnitCreatesOnlyTheUnit(t *testing.T) {
	directory := t.TempDir()
	path, err := installHostUnit(directory)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(directory, HostUnitName); path != want {
		t.Fatalf("unit path = %q, want %q", path, want)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != string(hostUnit) {
		t.Error("created unit differs from the embedded unit")
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o644 {
		t.Errorf("unit permissions = %o, want 0644", mode)
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != HostUnitName {
		t.Errorf("unexpected directory contents: %v", entries)
	}
}

func TestInstallHostUnitPreservesExistingUnit(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, HostUnitName)
	const existing = "# Site-specific unit\n"
	if err := os.WriteFile(path, []byte(existing), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := installHostUnit(directory); !errors.Is(err, os.ErrExist) {
		t.Fatalf("installHostUnit returned %v, want file already exists", err)
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != existing {
		t.Errorf("existing unit was replaced: %q", contents)
	}
}
