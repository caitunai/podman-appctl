package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/caitunai/appnet/internal/atomicfile"
	"github.com/caitunai/appnet/internal/identity"
)

// RemoveBridge authorizes the caller and runs cleanup before publishing the new configuration.
func RemoveBridge(name string, caller uint32, prepare func(HostNetwork, HostNetworks, HostNetworks) (func() error, error)) (Result, error) {
	if os.Geteuid() != 0 {
		return Result{}, errors.New("removing a bridge configuration requires root")
	}
	return removeBridge(DefaultPath, name, caller, prepare)
}

func removeBridge(path, bridge string, caller uint32, prepare func(HostNetwork, HostNetworks, HostNetworks) (func() error, error)) (result Result, err error) {
	if err := validateInterface("bridge", bridge); err != nil {
		return result, err
	}
	directory, name := filepath.Dir(path), filepath.Base(path)
	root, dir, _, err := openConfigDirectory(directory)
	if err != nil {
		return result, err
	}
	defer func() { _ = root.Close() }()
	defer func() { _ = dir.Close() }()
	active, err := root.Lstat(name)
	if err != nil {
		return result, fmt.Errorf("inspect %q: %w", path, err)
	}
	uid := uint32(os.Geteuid())
	if !active.Mode().IsRegular() || !protected(active, uid) {
		return result, fmt.Errorf("configuration %q must be a regular file owned and writable only by its owner", path)
	}
	data, err := root.ReadFile(name)
	if err != nil {
		return result, err
	}
	settings, err := decodeHostConfig(bytes.NewReader(data), path)
	if err != nil {
		return result, err
	}
	current, err := settings.networks()
	if err != nil {
		return result, err
	}
	if !slices.ContainsFunc(current, func(host HostNetwork) bool { return host.Bridge == bridge }) {
		return result, nil
	}
	target, err := current.Bridge(bridge)
	if err != nil {
		return result, err
	}
	if caller != 0 && caller != target.OwnerUID {
		return result, fmt.Errorf("UID %d is not authorized to remove bridge %q. %s", caller, bridge, identity.AdministratorHint)
	}
	resolver := "resolv." + bridge + ".conf"
	if target.Primary {
		settings.Host.BridgeDisabled = true
		settings.Host.Bridge, settings.Host.Subnet, settings.Host.Gateway = "", "", ""
		settings.Host.OwnerUID = 0
		resolver = resolverName
	} else {
		settings.Bridges = slices.DeleteFunc(settings.Bridges, func(item bridgeSettings) bool { return item.Bridge == bridge })
	}
	remaining, err := settings.networks()
	if err != nil {
		return result, err
	}
	contents, _ := renderTemplate(settings.Host)
	for _, item := range settings.Bridges {
		contents = append(contents, renderBridge(item)...)
	}
	if _, err := decodeHostConfig(bytes.NewReader(contents), path); err != nil {
		return result, err
	}
	resolverInfo, err := root.Lstat(resolver)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	if resolverInfo != nil && (!resolverInfo.Mode().IsRegular() || !protected(resolverInfo, uid)) {
		return result, fmt.Errorf("resolver file %q must be a regular file owned and writable only by its owner", filepath.Join(directory, resolver))
	}
	cleanup, err := prepare(target, current, remaining)
	if err != nil {
		return result, err
	}
	stamp := time.Now().UTC().Format(time.RFC3339)
	_, result.BackupPath, err = backupConfigFile(root, name, stamp)
	if err != nil {
		return result, err
	}
	if resolverInfo != nil {
		_, result.ResolverBackupPath, err = backupConfigFile(root, resolver, stamp)
		if err != nil {
			return result, err
		}
	}
	if err := dir.Sync(); err != nil {
		return result, fmt.Errorf("sync bridge removal backups: %w", err)
	}
	if err := cleanup(); err != nil {
		return result, err
	}
	if resolverInfo != nil {
		if err := root.Remove(resolver); err != nil {
			return result, fmt.Errorf("remove resolver file %q: %w", filepath.Join(directory, resolver), err)
		}
		result.ResolverPath = filepath.Join(directory, resolver)
	}
	if err := atomicfile.Write(root, name, contents, active.Mode().Perm(), true); err != nil {
		return result, fmt.Errorf("publish bridge removal in %q: %w", path, err)
	}
	result.Path = path
	return result, nil
}
