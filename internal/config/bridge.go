package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/caitunai/appnet/internal/atomicfile"
	"github.com/caitunai/appnet/internal/identity"
)

// AddBridge adds a bridge definition and its container resolver configuration.
func AddBridge(name, subnet, gateway, lanInterface, lanAddress string) (Result, error) {
	if err := identity.RequireAdministrator("adding a bridge configuration"); err != nil {
		return Result{}, err
	}
	return addBridge(DefaultPath, bridgeSettings{
		Bridge: name, Subnet: subnet, Gateway: gateway, LANInterface: lanInterface, LANAddress: lanAddress,
	})
}

func addBridge(path string, bridge bridgeSettings) (result Result, resultErr error) {
	if err := validateInterface("bridge", bridge.Bridge); err != nil {
		return result, err
	}
	directory, name := filepath.Dir(path), filepath.Base(path)
	root, dir, info, err := openConfigDirectory(directory)
	if err != nil {
		return result, err
	}
	defer func() { _ = root.Close() }()
	defer func() { _ = dir.Close() }()
	uid := uint32(os.Geteuid())
	active, err := root.Lstat(name)
	if err != nil {
		return result, fmt.Errorf("inspect %q: %w", path, err)
	}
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
	if settings.Host.Bridge == bridge.Bridge {
		return result, fmt.Errorf("bridge %q is the default bridge", bridge.Bridge)
	}
	var existing bool
	for _, current := range settings.Bridges {
		if current.Bridge == bridge.Bridge {
			if current != bridge {
				return result, fmt.Errorf("bridge %q is already configured with different settings", bridge.Bridge)
			}
			existing = true
			break
		}
	}
	if !existing {
		settings.Bridges = append(settings.Bridges, bridge)
	}
	if _, err := settings.networks(); err != nil {
		return result, err
	}
	var contents []byte
	if !existing {
		contents = append(data, renderBridge(bridge)...)
		if _, err := decodeHostConfig(bytes.NewReader(contents), path); err != nil {
			// An existing inline array must be rendered as tables before it can grow.
			contents, _ = renderTemplate(settings.Host)
			for _, current := range settings.Bridges {
				contents = append(contents, renderBridge(current)...)
			}
			if _, err := decodeHostConfig(bytes.NewReader(contents), path); err != nil {
				return result, err
			}
		}
	}
	resolver := "resolv." + bridge.Bridge + ".conf"
	result.ResolverPath = filepath.Join(directory, resolver)
	resolverInfo, err := root.Lstat(resolver)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	if resolverInfo != nil && (!resolverInfo.Mode().IsRegular() || !protected(resolverInfo, uid)) {
		return result, fmt.Errorf("resolver file %q must be a regular file owned and writable only by its owner", result.ResolverPath)
	}
	if !existing {
		_, result.BackupPath, err = backupConfigFile(root, name, time.Now().UTC().Format(time.RFC3339))
		if err != nil {
			return result, err
		}
		if err := dir.Sync(); err != nil {
			return result, fmt.Errorf("sync configuration backup: %w", err)
		}
	}
	if info.Mode().Perm()&0o111 != 0o111 {
		if err := allowResolverAccess(dir, info.Mode()); err != nil {
			return result, err
		}
		defer func() {
			if resultErr != nil {
				resultErr = errors.Join(resultErr, dir.Chmod(info.Mode()))
			}
		}()
	}
	if resolverInfo == nil {
		contents, _ := renderResolver(bridge.Gateway)
		if err := atomicfile.Write(root, resolver, contents, 0o644, false); err != nil {
			return result, fmt.Errorf("write bridge resolver configuration: %w", err)
		}
		result.ResolverWritten = true
		defer func() {
			if resultErr != nil {
				resultErr = errors.Join(resultErr, root.Remove(resolver))
			}
		}()
	}
	if !existing {
		if err := atomicfile.Write(root, name, contents, active.Mode().Perm(), true); err != nil {
			return result, fmt.Errorf("write bridge configuration: %w", err)
		}
	}
	result.Path = path
	return result, nil
}

func renderBridge(bridge bridgeSettings) string {
	contents := fmt.Sprintf("\n\n[[bridges]]\nbridge = %q\nsubnet = %q\ngateway = %q\n", bridge.Bridge, bridge.Subnet, bridge.Gateway)
	if bridge.OwnerUID != 0 {
		contents += fmt.Sprintf("owner_uid = %d\n", bridge.OwnerUID)
	}
	if bridge.LANInterface != "" {
		contents += fmt.Sprintf("lan_interface = %q\nlan_address = %q\n", bridge.LANInterface, bridge.LANAddress)
	}
	return contents
}
