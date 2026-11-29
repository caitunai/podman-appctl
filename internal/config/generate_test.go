package config

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/caitunai/appnet/internal/atomicfile"
)

func TestGeneratePreservesAndBacksUpActiveConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "appnet", "config.toml")
	created, err := generate(path, Create, hostSettings{})
	if err != nil {
		t.Fatal(err)
	}
	if created.Path != path || created.BackupPath != "" {
		t.Fatalf("unexpected first generation result: %+v", created)
	}
	if len(created.MissingFields) != 4 {
		t.Fatalf("missing fields = %v, want four host fields", created.MissingFields)
	}
	assertConfigFile(t, path, string(defaultTemplate))

	// An invalid file must still be backed up verbatim before a reset.
	const original = "# Existing local configuration\ninvalid TOML\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := generate(path, Create, hostSettings{}); err == nil {
		t.Fatal("default generation overwrote the existing configuration")
	}
	assertConfigFile(t, path, original)

	preview, err := generate(path, Preview, hostSettings{})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(preview.Path) != filepath.Dir(path) || !strings.HasPrefix(filepath.Base(preview.Path), "config.new.") {
		t.Fatalf("unexpected preview path: %q", preview.Path)
	}
	assertConfigFile(t, path, original)
	assertConfigFile(t, preview.Path, string(defaultTemplate))
	assertConfigFile(t, preview.BackupPath, original)

	reset, err := generate(path, Overwrite, hostSettings{})
	if err != nil {
		t.Fatal(err)
	}
	if reset.Path != path || reset.BackupPath == preview.BackupPath {
		t.Fatalf("unexpected reset result: %+v", reset)
	}
	assertConfigFile(t, reset.BackupPath, original)
	assertConfigFile(t, preview.BackupPath, original)
	assertConfigFile(t, path, string(defaultTemplate))
}

func TestGenerateFillsDetectedHostFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	result, err := generate(path, Create, hostSettings{
		Subnet:       "10.201.116.0/24",
		Gateway:      "10.201.116.1",
		LANInterface: "ens18",
		LANAddress:   "172.17.37.116",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.MissingFields) != 0 {
		t.Fatalf("unexpected missing fields: %v", result.MissingFields)
	}
	if err := Validate(path); err != nil {
		t.Fatalf("generated configuration is invalid: %v", err)
	}
}

func TestRenderTemplateLeavesUndetectedFieldsBlank(t *testing.T) {
	contents, missing := renderTemplate(hostSettings{LANInterface: "ens18"})
	wantMissing := []string{"host.subnet", "host.gateway", "host.lan_address"}
	if !slices.Equal(missing, wantMissing) {
		t.Fatalf("missing fields = %v, want %v", missing, wantMissing)
	}
	wantContents := strings.Replace(string(defaultTemplate), `lan_interface = ""`, `lan_interface = "ens18"`, 1)
	if string(contents) != wantContents {
		t.Fatal("template content differed outside the detected LAN interface")
	}
}

func TestOverwriteRejectsMissingConfigAndSymlink(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "config.toml")
	if _, err := generate(path, Overwrite, hostSettings{}); err == nil {
		t.Fatal("overwrite succeeded with no active configuration")
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("active configuration should be absent, got %v", err)
	}

	target := filepath.Join(directory, "target.toml")
	if err := os.WriteFile(target, []byte(validHostTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := generate(path, Overwrite, hostSettings{}); err == nil {
		t.Fatal("overwrite accepted a symbolic link")
	}
	if got, err := os.Readlink(path); err != nil || got != target {
		t.Fatalf("active symlink changed: target %q, error %v", got, err)
	}
	assertConfigFile(t, target, validHostTOML)
}

func TestPublishDoesNotReplaceExistingBackup(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	const name = "config.toml.bak.test"
	if err := root.WriteFile(name, []byte(validHostTOML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := atomicfile.Write(root, name, defaultTemplate, 0o600, false); !errors.Is(err, os.ErrExist) {
		t.Fatalf("atomic write returned %v, want file already exists", err)
	}
	assertConfigFile(t, filepath.Join(root.Name(), name), validHostTOML)
}

func TestPublishTimestampedHandlesSameSecond(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	const prefix = "config.new.2026-11-29T12:34:56Z"
	first, err := publishTimestamped(root, prefix, ".toml", []byte(validHostTOML))
	if err != nil {
		t.Fatal(err)
	}
	second, err := publishTimestamped(root, prefix, ".toml", defaultTemplate)
	if err != nil {
		t.Fatal(err)
	}
	if first != prefix+".toml" || first == second || !strings.HasPrefix(second, prefix+".") || !strings.HasSuffix(second, ".toml") {
		t.Fatalf("unexpected artifact names: %q and %q", first, second)
	}
	assertConfigFile(t, filepath.Join(root.Name(), first), validHostTOML)
	assertConfigFile(t, filepath.Join(root.Name(), second), string(defaultTemplate))
}

func assertConfigFile(t *testing.T, path, want string) {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != want {
		t.Fatalf("unexpected contents in %q", path)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("%q has permissions %o, want 0600", path, info.Mode().Perm())
	}
}
