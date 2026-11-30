package network

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
	"os"

	"github.com/spf13/viper"
	"golang.org/x/sys/unix"

	"github.com/caitunai/appnet/internal/atomicfile"
	"github.com/caitunai/appnet/internal/config"
)

const (
	registryFile    = "services.toml"
	attachmentsFile = "attachments.json"
)

type serviceStore struct {
	registryRoot *os.Root
	runtimeRoot  *os.Root
	lock         *os.File
	entries      map[string]Registration
	attachments  map[string]attachment
}

func openServiceStore(registryPath, runtimePath string) (*serviceStore, error) {
	store := &serviceStore{}
	if err := store.open(registryPath, runtimePath, false); err != nil {
		store.close()
		return nil, err
	}
	return store, nil
}

func openStatusStore(registryPath, runtimePath string) (*serviceStore, error) {
	store := &serviceStore{}
	if err := store.open(registryPath, runtimePath, true); err != nil {
		store.close()
		return nil, err
	}
	return store, nil
}

func (store *serviceStore) open(registryPath, runtimePath string, readOnly bool) error {
	openDirectory, lockMode := serviceDirectory, unix.LOCK_EX
	if readOnly {
		openDirectory, lockMode = openServiceDirectory, unix.LOCK_SH
	}
	var err error
	store.registryRoot, err = openDirectory(registryPath)
	if err != nil && (!readOnly || !errors.Is(err, os.ErrNotExist)) {
		return err
	}
	if store.registryRoot != nil {
		store.lock, err = store.registryRoot.Open(".")
		if err != nil {
			return fmt.Errorf("open service registry lock: %w", err)
		}
		if err := unix.Flock(int(store.lock.Fd()), lockMode); err != nil {
			return fmt.Errorf("lock service registry: %w", err)
		}
	}
	store.runtimeRoot, err = openDirectory(runtimePath)
	if err != nil && (!readOnly || !errors.Is(err, os.ErrNotExist)) {
		return err
	}
	registry, err := readServiceFile(store.registryRoot, registryFile)
	if err != nil {
		return err
	}
	store.entries, err = decodeRegistry(registry)
	if err != nil {
		return fmt.Errorf("read service registry: %w", err)
	}
	data, err := readServiceFile(store.runtimeRoot, attachmentsFile)
	if err != nil {
		return err
	}
	store.attachments, err = decodeAttachments(data)
	if err != nil {
		return fmt.Errorf("read attachments: %w", err)
	}
	for service, current := range store.attachments {
		if entry, exists := store.entries[service]; exists && entry != current.Registration {
			return fmt.Errorf("attachment for service %q differs from its registration", service)
		}
	}
	return nil
}

func decodeAttachments(data []byte) (map[string]attachment, error) {
	attachments := make(map[string]attachment)
	if data == nil {
		return attachments, nil
	}
	if err := json.Unmarshal(data, &attachments, json.RejectUnknownMembers(true)); err != nil {
		return nil, err
	}
	if attachments == nil {
		return nil, errors.New("invalid empty attachments record")
	}
	for service, current := range attachments {
		if err := current.Registration.validate(service, true); err != nil {
			return nil, err
		}
		if !hostVethName.MatchString(current.HostInterface) || !containerID.MatchString(current.ContainerID) || current.NetNS.Inode == 0 ||
			current.Bridge == "" || current.CIDR.Addr() != current.Registration.IPv4 || !current.Gateway.Is4() || !current.CIDR.Contains(current.Gateway) ||
			current.VethGroup > math.MaxInt32 || (current.PodID == "") != (current.Registration.PodName == "") ||
			current.PodID != "" && (!containerID.MatchString(current.PodID) || current.PodID == current.ContainerID) ||
			current.Registration.BridgeName != "" && current.Registration.BridgeName != current.Bridge {
			return nil, fmt.Errorf("invalid attachment record for service %q", service)
		}
		if current.VethGroup == 0 {
			// Records from before group configuration used the original default group.
			current.VethGroup = config.DefaultVethGroup
			attachments[service] = current
		}
	}
	return attachments, nil
}

func (store *serviceStore) checkRegisteredBridges(networks config.HostNetworks) error {
	for service, entry := range store.entries {
		if _, err := networks.Bridge(entry.BridgeName); err != nil {
			return fmt.Errorf("registered service %q: %w", service, err)
		}
	}
	for service, attached := range store.attachments {
		if _, err := networks.Bridge(attached.Bridge); err != nil {
			return fmt.Errorf("detach service %q before removing its bridge: %w", service, err)
		}
	}
	return nil
}

func (store *serviceStore) close() {
	if store.runtimeRoot != nil {
		_ = store.runtimeRoot.Close()
	}
	if store.lock != nil {
		_ = store.lock.Close()
	}
	if store.registryRoot != nil {
		_ = store.registryRoot.Close()
	}
}

func serviceDirectory(path string) (*os.Root, error) {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("create service directory %q: %w", path, err)
	}
	return openServiceDirectory(path)
}

func openServiceDirectory(path string) (*os.Root, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect service directory %q: %w", path, err)
	}
	if !info.IsDir() || !rootOwned(info) {
		return nil, fmt.Errorf("service directory %q must be owned and writable only by root", path)
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, fmt.Errorf("open service directory %q: %w", path, err)
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) || !rootOwned(opened) {
		_ = root.Close()
		return nil, fmt.Errorf("service directory %q changed while opening it", path)
	}
	return root, nil
}

func rootOwned(info os.FileInfo) bool {
	return ownerUID(info) == 0 && info.Mode().Perm()&0o022 == 0
}

func readServiceFile(root *os.Root, name string) ([]byte, error) {
	if root == nil {
		return nil, nil
	}
	file, err := root.OpenFile(name, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", name, err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect %s: %w", name, err)
	}
	if !info.Mode().IsRegular() || !rootOwned(info) {
		return nil, fmt.Errorf("%s must be a regular file owned and writable only by root", name)
	}
	return io.ReadAll(file)
}

func decodeRegistry(data []byte) (map[string]Registration, error) {
	entries := make(map[string]Registration)
	if data == nil {
		return entries, nil
	}
	decoder, err := viper.NewCodecRegistry().Decoder("toml")
	if err != nil {
		return nil, err
	}
	raw := make(map[string]any)
	if err := decoder.Decode(data, raw); err != nil {
		return nil, err
	}
	services, ok := raw["services"].(map[string]any)
	if len(raw) != 2 || raw["version"] != int64(serviceVersion) || !ok {
		return nil, errors.New("expected version = 1 and a services table")
	}
	for service, value := range services {
		fields, ok := value.(map[string]any)
		bridge, hasBridge := fields["bridge"]
		bridgeName, bridgeOK := bridge.(string)
		if !ok || len(fields) != 4 && len(fields) != 5 || hasBridge && (!bridgeOK || bridgeName == "") || len(fields) == 5 && !hasBridge {
			return nil, fmt.Errorf("invalid fields for service %q", service)
		}
		project, projectOK := fields["project"].(string)
		container, containerOK := fields["container_name"].(string)
		pod, podOK := fields["pod_name"].(string)
		uid, uidOK := fields["owner_uid"].(int64)
		ip, ipOK := fields["ipv4"].(string)
		if !projectOK || containerOK == podOK || !uidOK || uid <= 0 || uid >= int64(^uint32(0)) || !ipOK {
			return nil, fmt.Errorf("invalid fields for service %q", service)
		}
		addr, err := netip.ParseAddr(ip)
		if err != nil {
			return nil, fmt.Errorf("invalid IPv4 address for service %q: %w", service, err)
		}
		entry := Registration{Project: project, OwnerUID: uint32(uid), ContainerName: container, PodName: pod, BridgeName: bridgeName, IPv4: addr}
		if err := entry.validate(service, true); err != nil {
			return nil, err
		}
		if err := checkRegistrationConflict(entries, service, entry); err != nil {
			return nil, err
		}
		entries[service] = entry
	}
	return entries, nil
}

func checkRegistrationConflict(entries map[string]Registration, service string, entry Registration) error {
	for name, other := range entries {
		if name == service {
			continue
		}
		if other.IPv4 == entry.IPv4 || entry.sameTarget(other) {
			return fmt.Errorf("service %q conflicts with the IPv4 address or Podman target of service %q", service, name)
		}
	}
	return nil
}

func (store *serviceStore) saveRegistry() error {
	services := make(map[string]map[string]any, len(store.entries))
	for name, entry := range store.entries {
		fields := map[string]any{
			"project": entry.Project, "owner_uid": entry.OwnerUID, "ipv4": entry.IPv4.String(),
		}
		if entry.PodName != "" {
			fields["pod_name"] = entry.PodName
		} else {
			fields["container_name"] = entry.ContainerName
		}
		if entry.BridgeName != "" {
			fields["bridge"] = entry.BridgeName
		}
		services[name] = fields
	}
	encoder, err := viper.NewCodecRegistry().Encoder("toml")
	if err != nil {
		return err
	}
	data, err := encoder.Encode(map[string]any{"version": serviceVersion, "services": services})
	if err != nil {
		return fmt.Errorf("encode service registry: %w", err)
	}
	if err := atomicfile.Write(store.registryRoot, registryFile, data, 0o600, true); err != nil {
		return fmt.Errorf("write service registry: %w", err)
	}
	return nil
}

func (store *serviceStore) saveAttachments() error {
	data, err := json.Marshal(store.attachments)
	if err != nil {
		return fmt.Errorf("encode attachments: %w", err)
	}
	if err := atomicfile.Write(store.runtimeRoot, attachmentsFile, data, 0o600, true); err != nil {
		return fmt.Errorf("write attachments: %w", err)
	}
	return nil
}
