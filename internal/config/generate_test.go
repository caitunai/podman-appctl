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
	if !created.ResolverWritten || !created.ResolverNeedsNameserver {
		t.Fatalf("expected a resolver template requiring a nameserver: %+v", created)
	}
	assertResolverFile(t, created.ResolverPath, "\n# nameserver <reachable DNS IPv4 address>\n", 0o644)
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
	if !result.ResolverWritten || result.ResolverNeedsNameserver {
		t.Fatalf("unexpected resolver result: %+v", result)
	}
	assertResolverFile(t, result.ResolverPath, "\nnameserver 10.201.116.1\n", 0o644)
}

func TestGenerateAddsResolverToExistingConfiguration(t *testing.T) {
	for _, mode := range []Mode{Create, Preview, Overwrite} {
		directory := filepath.Join(t.TempDir(), "appnet")
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(directory, "config.toml")
		if err := os.WriteFile(path, []byte(validHostTOML), 0o600); err != nil {
			t.Fatal(err)
		}
		result, err := generate(path, mode, hostSettings{Gateway: "10.201.116.1"})
		if err != nil {
			t.Fatal(err)
		}
		if !result.ResolverWritten || result.ResolverNeedsNameserver || result.ResolverBackupPath != "" {
			t.Fatalf("mode %d returned unexpected resolver result: %+v", mode, result)
		}
		resolver := filepath.Join(directory, resolverName)
		var wantDirectoryMode os.FileMode = 0o711
		switch mode {
		case Create:
			if result.Path != "" || result.BackupPath != "" || result.ResolverPath != resolver {
				t.Fatalf("resolver-only upgrade unexpectedly generated a TOML file: %+v", result)
			}
			assertResolverFile(t, resolver, "\nnameserver 10.201.1.1\n", 0o644)
			assertConfigFile(t, path, validHostTOML)
		case Preview:
			if !strings.HasPrefix(filepath.Base(result.ResolverPath), "resolv.new.") {
				t.Fatalf("unexpected resolver preview path: %q", result.ResolverPath)
			}
			assertResolverFile(t, result.ResolverPath, "\nnameserver 10.201.116.1\n", 0o600)
			if _, err := os.Lstat(resolver); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("preview created the active resolver, stat returned %v", err)
			}
			assertConfigFile(t, path, validHostTOML)
			wantDirectoryMode = 0o700
		case Overwrite:
			if result.ResolverPath != resolver {
				t.Fatalf("unexpected active resolver path: %q", result.ResolverPath)
			}
			assertResolverFile(t, resolver, "\nnameserver 10.201.116.1\n", 0o644)
		}
		info, err := os.Stat(directory)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != wantDirectoryMode {
			t.Errorf("configuration directory mode = %o, want %o", mode, wantDirectoryMode)
		}
	}
}

func TestGenerateBacksUpCustomizedResolver(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	if _, err := generate(path, Create, hostSettings{}); err != nil {
		t.Fatal(err)
	}
	resolver := filepath.Join(filepath.Dir(path), resolverName)
	const custom = "nameserver 10.10.10.53\nsearch example.net\n"
	if err := os.WriteFile(resolver, []byte(custom), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []Mode{Preview, Overwrite} {
		result, err := generate(path, mode, hostSettings{Gateway: "10.201.116.1"})
		if err != nil {
			t.Fatal(err)
		}
		if !result.ResolverWritten || !strings.HasPrefix(filepath.Base(result.ResolverBackupPath), "resolv.conf.bak.") {
			t.Fatalf("mode %d returned unexpected resolver result: %+v", mode, result)
		}
		assertConfigFile(t, result.ResolverBackupPath, custom)
		if mode == Preview {
			if result.ResolverPath == resolver {
				t.Fatalf("preview wrote to the active resolver: %+v", result)
			}
			assertResolverFile(t, result.ResolverPath, "\nnameserver 10.201.116.1\n", 0o600)
			contents, err := os.ReadFile(resolver)
			if err != nil || string(contents) != custom {
				t.Fatalf("preview changed active resolver, contents %q, error %v", contents, err)
			}
		} else {
			if result.ResolverPath != resolver {
				t.Fatalf("overwrite did not target the active resolver: %+v", result)
			}
			want, _ := renderResolver("10.201.116.1")
			assertResolverFile(t, resolver, string(want), 0o644)
		}
	}
}

func TestGenerateKeepsDirectoryPrivateWhenOtherFilesWouldBeExposed(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "appnet")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(directory, "config.toml")
	other := filepath.Join(directory, "private.txt")
	if err := os.WriteFile(other, []byte("private data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(other, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := generate(path, Create, hostSettings{}); err == nil || !strings.Contains(err.Error(), "private.txt") {
		t.Fatalf("generate returned %v, want inaccessible private file error", err)
	}
	for _, filename := range []string{path, filepath.Join(directory, resolverName)} {
		if _, err := os.Lstat(filename); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%q should not have been created, got %v", filename, err)
		}
	}
	info, err := os.Stat(directory)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o700 {
		t.Errorf("configuration directory mode = %o, want 0700", mode)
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

func assertResolverFile(t *testing.T, path, want string, wantMode os.FileMode) {
	t.Helper()
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(contents), want) {
		t.Fatalf("resolver contents = %q, want %q", contents, want)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != wantMode {
		t.Errorf("resolver file mode = %o, want %o", mode, wantMode)
	}
}
