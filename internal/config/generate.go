package config

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/caitunai/appnet/internal/atomicfile"
	"github.com/caitunai/appnet/internal/identity"
)

// DefaultPath is the active host configuration path.
const DefaultPath = "/etc/appnet/config.toml"

const resolverName = "resolv.conf"

//go:embed config.default.toml
var defaultTemplate []byte

// Mode selects how to publish the embedded template.
type Mode uint8

const (
	Create Mode = iota
	Preview
	Overwrite
)

// Result records the template, backup and resolver paths. A backup can exist even when publication fails.
type Result struct {
	Path                    string
	BackupPath              string
	MissingFields           []string
	ResolverPath            string
	ResolverBackupPath      string
	ResolverWritten         bool
	ResolverNeedsNameserver bool
}

// Generate writes the default template to the host configuration directory as root.
func Generate(mode Mode) (Result, error) {
	if err := identity.RequireAdministrator("generating host configuration"); err != nil {
		return Result{}, err
	}

	return generate(DefaultPath, mode, discoverHostDefaults())
}

func generate(path string, mode Mode, defaults hostSettings) (result Result, resultErr error) {
	if mode != Create && mode != Preview && mode != Overwrite {
		return result, fmt.Errorf("unknown config generation mode %d", mode)
	}

	directory, name := filepath.Split(path)
	directory = filepath.Clean(directory)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return result, fmt.Errorf("create configuration directory %q: %w", directory, err)
	}
	uid := uint32(os.Geteuid())
	root, dir, openedInfo, err := openConfigDirectory(directory)
	if err != nil {
		return result, err
	}
	defer func() { _ = root.Close() }()
	defer func() { _ = dir.Close() }()

	active, err := root.Lstat(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, fmt.Errorf("inspect active configuration %q: %w", path, err)
	}
	resolverPath := filepath.Join(directory, resolverName)
	resolver, err := root.Lstat(resolverName)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, fmt.Errorf("inspect resolver configuration %q: %w", resolverPath, err)
	}
	switch {
	case active != nil && mode == Create && resolver != nil:
		return result, fmt.Errorf("configuration %q already exists (use --new or --overwrite)", path)
	case active == nil && mode == Overwrite:
		return result, fmt.Errorf("configuration %q does not exist (use appnet config to create it)", path)
	case active != nil && (!active.Mode().IsRegular() || !protected(active, uid)):
		return result, fmt.Errorf("configuration %q must be a regular file owned by the invoking user and writable only by its owner", path)
	case mode != Create && resolver != nil && (!resolver.Mode().IsRegular() || !protected(resolver, uid)):
		return result, fmt.Errorf("resolver configuration %q must be a regular file owned by the invoking user and writable only by its owner", resolverPath)
	}

	stamp := time.Now().UTC().Format(time.RFC3339)
	gateway := defaults.Gateway
	var originalResolver []byte
	var bridges []bridgeSettings
	if mode == Create && active != nil {
		original, err := root.ReadFile(name)
		if err != nil {
			return result, fmt.Errorf("read active configuration %q: %w", path, err)
		}
		// A resolver-only upgrade uses the active gateway, even if autodetection suggests another one.
		settings, err := decodeHostConfig(bytes.NewReader(original), path)
		gateway = ""
		if err == nil {
			if settings.Host.BridgeDisabled {
				return result, fmt.Errorf("configuration %q already exists with no default bridge (use config add-bridge)", path)
			}
			gateway = settings.Host.Gateway
		}
	}
	if mode != Create {
		if active != nil {
			var original []byte
			original, result.BackupPath, err = backupConfigFile(root, name, stamp)
			if err != nil {
				return result, err
			}
			if previous, err := decodeHostConfig(bytes.NewReader(original), path); err == nil {
				bridges = previous.Bridges
				if len(bridges) != 0 || previous.Host.BridgeDisabled || previous.Host.OwnerUID != 0 {
					defaults, gateway = previous.Host, previous.Host.Gateway
				}
			}
		}
		if resolver != nil {
			originalResolver, result.ResolverBackupPath, err = backupConfigFile(root, resolverName, stamp)
			if err != nil {
				return result, err
			}
		}
		if result.BackupPath != "" || result.ResolverBackupPath != "" {
			if err := dir.Sync(); err != nil {
				return result, fmt.Errorf("sync configuration backups: %w", err)
			}
		}
	}
	contents, missing := renderTemplate(defaults)
	for _, bridge := range bridges {
		contents = append(contents, renderBridge(bridge)...)
	}
	resolverContents, needsNameserver := renderResolver(gateway)
	if mode == Preview {
		result.Path, result.ResolverPath, err = publishPreviews(root, stamp, contents, resolverContents)
		if err == nil {
			result.MissingFields = missing
			result.ResolverWritten = true
			result.ResolverNeedsNameserver = needsNameserver
		}
		return result, err
	}
	if defaults.BridgeDisabled {
		if err := atomicfile.Write(root, name, contents, 0o600, true); err != nil {
			return result, fmt.Errorf("write template %q: %w", path, err)
		}
		result.Path, result.MissingFields = path, missing
		return result, nil
	}

	// Rootless Podman must be able to traverse the directory to open resolv.conf.
	oldMode := openedInfo.Mode()
	if oldMode.Perm()&0o111 != 0o111 {
		if err := allowResolverAccess(dir, oldMode); err != nil {
			return result, fmt.Errorf("allow traversal of configuration directory %q: %w", directory, err)
		}
		defer func() {
			if resultErr != nil {
				if err := dir.Chmod(oldMode); err != nil {
					resultErr = errors.Join(resultErr, fmt.Errorf("restore configuration directory permissions %q: %w", directory, err))
				}
			}
		}()
	}
	result.ResolverPath = resolverPath
	if resolver == nil || mode == Overwrite {
		if err := atomicfile.Write(root, resolverName, resolverContents, 0o644, resolver != nil); err != nil {
			return result, fmt.Errorf("write resolver configuration %q: %w", resolverPath, err)
		}
		result.ResolverWritten = true
		result.ResolverNeedsNameserver = needsNameserver
		defer func() {
			if resultErr == nil {
				return
			}
			var err error
			if resolver != nil {
				err = atomicfile.Write(root, resolverName, originalResolver, resolver.Mode().Perm(), true)
			} else {
				err = root.Remove(resolverName)
			}
			if err != nil {
				resultErr = errors.Join(resultErr, fmt.Errorf("roll back resolver configuration %q: %w", resolverPath, err))
			} else {
				result.ResolverWritten = false
				result.ResolverNeedsNameserver = false
				if resolver == nil {
					result.ResolverPath = ""
				}
			}
		}()
	}
	if active != nil && mode == Create {
		return result, nil
	}

	if err := atomicfile.Write(root, name, contents, 0o600, mode == Overwrite); err != nil {
		return result, fmt.Errorf("write template %q: %w", path, err)
	}
	result.Path = filepath.Join(directory, name)
	result.MissingFields = missing
	return result, nil
}

func openConfigDirectory(directory string) (_ *os.Root, _ *os.File, _ os.FileInfo, resultErr error) {
	info, err := os.Lstat(directory)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("inspect configuration directory %q: %w", directory, err)
	}
	uid := uint32(os.Geteuid())
	if !info.IsDir() || !protected(info, uid) {
		return nil, nil, nil, fmt.Errorf("configuration directory %q must be owned by the invoking user and writable only by its owner", directory)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("open configuration directory %q: %w", directory, err)
	}
	defer func() {
		if resultErr != nil {
			_ = root.Close()
		}
	}()
	dir, err := root.Open(".")
	if err != nil {
		return nil, nil, nil, fmt.Errorf("open directory for locking: %w", err)
	}
	defer func() {
		if resultErr != nil {
			_ = dir.Close()
		}
	}()
	// All config writers lock the same directory through backup and publication.
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX); err != nil {
		return nil, nil, nil, fmt.Errorf("lock configuration directory: %w", err)
	}
	openedInfo, err := dir.Stat()
	if err != nil {
		return nil, nil, nil, fmt.Errorf("inspect locked configuration directory: %w", err)
	}
	if !os.SameFile(info, openedInfo) || !protected(openedInfo, uid) {
		return nil, nil, nil, fmt.Errorf("configuration directory %q changed while opening it", directory)
	}
	return root, dir, openedInfo, nil
}

func backupConfigFile(root *os.Root, name, stamp string) ([]byte, string, error) {
	original, err := root.ReadFile(name)
	if err != nil {
		return nil, "", fmt.Errorf("read %q for backup: %w", filepath.Join(root.Name(), name), err)
	}
	backup, err := publishTimestamped(root, name+".bak."+stamp, "", original)
	path := filepath.Join(root.Name(), backup)
	if err != nil {
		return nil, "", fmt.Errorf("write backup %q: %w", path, err)
	}
	return original, path, nil
}

func publishPreviews(root *os.Root, stamp string, configContents, resolverContents []byte) (string, string, error) {
	configName, err := publishTimestamped(root, "config.new."+stamp, ".toml", configContents)
	configPath := filepath.Join(root.Name(), configName)
	if err != nil {
		return "", "", fmt.Errorf("write template %q: %w", configPath, err)
	}
	resolver, err := publishTimestamped(root, "resolv.new."+stamp, ".conf", resolverContents)
	resolverPath := filepath.Join(root.Name(), resolver)
	if err != nil {
		writeErr := fmt.Errorf("write resolver template %q: %w", resolverPath, err)
		if cleanupErr := root.Remove(configName); cleanupErr != nil {
			return "", "", errors.Join(writeErr, fmt.Errorf("roll back template %q: %w", configPath, cleanupErr))
		}
		return "", "", writeErr
	}
	return configPath, resolverPath, nil
}

func allowResolverAccess(dir *os.File, mode os.FileMode) error {
	// Adding search permission must not expose other files in a formerly private directory.
	newSearch := 0o011 &^ mode.Perm()
	if newSearch != 0 {
		entries, err := dir.ReadDir(-1)
		if err != nil {
			return err
		}
		exposed := newSearch | newSearch<<1 | newSearch<<2
		for _, entry := range entries {
			if entry.Name() == resolverName {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Mode().Perm()&exposed != 0 {
				return fmt.Errorf("restrict permissions on %q before enabling directory traversal", entry.Name())
			}
		}
	}
	return dir.Chmod(mode | 0o111)
}

func renderResolver(gateway string) ([]byte, bool) {
	const header = "# Appnet container DNS. Bind-mount this file as /etc/resolv.conf.\n" +
		"# Use the Appnet bridge address when a DNS server listens there.\n"
	address, err := netip.ParseAddr(gateway)
	if err != nil || !address.Is4() || !address.IsGlobalUnicast() {
		return []byte(header + "# nameserver <reachable DNS IPv4 address>\n"), true
	}
	return []byte(header + "nameserver " + address.String() + "\n"), false
}

func renderTemplate(defaults hostSettings) ([]byte, []string) {
	fields := map[string]string{
		"subnet":        defaults.Subnet,
		"gateway":       defaults.Gateway,
		"lan_interface": defaults.LANInterface,
		"lan_address":   defaults.LANAddress,
	}
	overrides := make(map[string]string)
	if defaults.Bridge != "" {
		overrides["bridge"] = strconv.Quote(defaults.Bridge)
	}
	if defaults.BridgeGroup != 0 {
		overrides["bridge_group"] = strconv.FormatInt(defaults.BridgeGroup, 10)
	}
	if defaults.VethGroup != 0 {
		overrides["veth_group"] = strconv.FormatInt(defaults.VethGroup, 10)
	}
	if defaults.VethPrefix != "" {
		overrides["veth_prefix"] = strconv.Quote(defaults.VethPrefix)
	}
	var rendered bytes.Buffer
	rendered.Grow(len(defaultTemplate))
	var missing []string
	for line := range strings.Lines(string(defaultTemplate)) {
		setting, _, _ := strings.Cut(line, " = ")
		if defaults.BridgeDisabled {
			switch setting {
			case "bridge":
				rendered.WriteString("bridge_disabled = true\n")
				continue
			case "subnet", "gateway":
				continue
			}
		}
		if value, ok := overrides[setting]; ok {
			rendered.WriteString(setting + " = " + value + "\n")
			continue
		}
		key, placeholder := strings.CutSuffix(line, " = \"\"\n")
		if value, ok := fields[key]; placeholder && ok {
			if value == "" {
				missing = append(missing, "host."+key)
			} else {
				line = key + " = " + strconv.Quote(value) + "\n"
			}
		}
		rendered.WriteString(line)
		if line == "[host]\n" && defaults.OwnerUID != 0 {
			fmt.Fprintf(&rendered, "owner_uid = %d\n", defaults.OwnerUID)
		}
	}
	return rendered.Bytes(), missing
}

func protected(info os.FileInfo, uid uint32) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uid && info.Mode().Perm()&0o022 == 0
}

func publishTimestamped(root *os.Root, prefix, extension string, contents []byte) (string, error) {
	name := prefix + extension
	err := atomicfile.Write(root, name, contents, 0o600, false)
	if errors.Is(err, os.ErrExist) {
		name = prefix + "." + rand.Text()[:8] + extension
		err = atomicfile.Write(root, name, contents, 0o600, false)
	}
	return name, err
}
