package config

import (
	"bytes"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// DefaultPath is the active host configuration path.
const DefaultPath = "/etc/appnet/config.toml"

//go:embed config.default.toml
var defaultTemplate []byte

// Mode selects how to publish the embedded template.
type Mode uint8

const (
	Create Mode = iota
	Preview
	Overwrite
)

// Result records the template and backup paths. A backup can exist even when publication fails.
type Result struct {
	Path          string
	BackupPath    string
	MissingFields []string
}

// Generate writes the default template to the host configuration directory as root.
func Generate(mode Mode) (Result, error) {
	if os.Geteuid() != 0 {
		return Result{}, errors.New("generating host configuration requires root")
	}

	return generate(DefaultPath, mode, discoverHostDefaults())
}

func generate(path string, mode Mode, defaults hostSettings) (Result, error) {
	var result Result
	if mode != Create && mode != Preview && mode != Overwrite {
		return result, fmt.Errorf("unknown config generation mode %d", mode)
	}

	directory, name := filepath.Split(path)
	directory = filepath.Clean(directory)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return result, fmt.Errorf("create configuration directory %q: %w", directory, err)
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return result, fmt.Errorf("inspect configuration directory %q: %w", directory, err)
	}
	if !info.IsDir() || !protected(info) {
		return result, fmt.Errorf("configuration directory %q must be owned by the invoking user and writable only by its owner", directory)
	}

	root, err := os.OpenRoot(directory)
	if err != nil {
		return result, fmt.Errorf("open configuration directory %q: %w", directory, err)
	}
	defer func() { _ = root.Close() }()
	dir, err := root.Open(".")
	if err != nil {
		return result, fmt.Errorf("open directory for locking: %w", err)
	}
	defer func() { _ = dir.Close() }()
	openedInfo, err := dir.Stat()
	if err != nil {
		return result, fmt.Errorf("inspect open configuration directory: %w", err)
	}
	if !os.SameFile(info, openedInfo) || !protected(openedInfo) {
		return result, fmt.Errorf("configuration directory %q changed while opening it", directory)
	}
	// All config writers lock the same directory through backup and publication.
	if err := unix.Flock(int(dir.Fd()), unix.LOCK_EX); err != nil {
		return result, fmt.Errorf("lock configuration directory: %w", err)
	}

	active, err := root.Lstat(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, fmt.Errorf("inspect active configuration %q: %w", path, err)
	}
	switch {
	case active != nil && mode == Create:
		return result, fmt.Errorf("configuration %q already exists (use --new or --overwrite)", path)
	case active == nil && mode == Overwrite:
		return result, fmt.Errorf("configuration %q does not exist (use appnet config to create it)", path)
	case active != nil && (!active.Mode().IsRegular() || !protected(active)):
		return result, fmt.Errorf("configuration %q must be a regular file owned by the invoking user and writable only by its owner", path)
	}

	stamp := time.Now().UTC().Format(time.RFC3339)
	if active != nil {
		original, err := root.ReadFile(name)
		if err != nil {
			return result, fmt.Errorf("read active configuration for backup: %w", err)
		}
		backupName, err := publishTimestamped(root, name+".bak."+stamp, "", original)
		if err != nil {
			return result, fmt.Errorf("write backup %q: %w", filepath.Join(directory, backupName), err)
		}
		result.BackupPath = filepath.Join(directory, backupName)
		if err := dir.Sync(); err != nil {
			return result, fmt.Errorf("sync configuration backup: %w", err)
		}
	}

	contents, missing := renderTemplate(defaults)
	if mode == Preview {
		name, err = publishTimestamped(root, "config.new."+stamp, ".toml", contents)
	} else {
		err = publish(root, name, contents, mode == Overwrite)
	}
	if err != nil {
		return result, fmt.Errorf("write template %q: %w", filepath.Join(directory, name), err)
	}
	result.Path = filepath.Join(directory, name)
	result.MissingFields = missing
	return result, nil
}

func renderTemplate(defaults hostSettings) ([]byte, []string) {
	fields := map[string]string{
		"subnet":        defaults.Subnet,
		"gateway":       defaults.Gateway,
		"lan_interface": defaults.LANInterface,
		"lan_address":   defaults.LANAddress,
	}
	var rendered bytes.Buffer
	rendered.Grow(len(defaultTemplate))
	var missing []string
	for line := range strings.Lines(string(defaultTemplate)) {
		key, placeholder := strings.CutSuffix(line, " = \"\"\n")
		if value, ok := fields[key]; placeholder && ok {
			if value == "" {
				missing = append(missing, "host."+key)
			} else {
				line = key + " = " + strconv.Quote(value) + "\n"
			}
		}
		rendered.WriteString(line)
	}
	return rendered.Bytes(), missing
}

func protected(info os.FileInfo) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && stat.Uid == uint32(os.Geteuid()) && info.Mode().Perm()&0o022 == 0
}

func publishTimestamped(root *os.Root, prefix, extension string, contents []byte) (string, error) {
	name := prefix + extension
	err := publish(root, name, contents, false)
	if errors.Is(err, os.ErrExist) {
		name = prefix + "." + rand.Text()[:8] + extension
		err = publish(root, name, contents, false)
	}
	return name, err
}

func publish(root *os.Root, name string, contents []byte, replace bool) error {
	staged := ".appnet-config-" + rand.Text()
	file, err := root.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(staged) }()

	err = file.Chmod(0o600)
	if err == nil {
		_, err = file.Write(contents)
	}
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	if replace {
		return root.Rename(staged, name)
	}
	// Linking publishes the complete file only if the destination is absent.
	return root.Link(staged, name)
}
