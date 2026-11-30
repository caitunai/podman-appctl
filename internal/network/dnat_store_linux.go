package network

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/viper"

	"github.com/caitunai/appnet/internal/atomicfile"
)

const (
	dnatFile        = "dnat.toml"
	dnatPendingFile = "dnat.pending.toml"
	dnatVersion     = 1
)

var errDNATPending = errors.New("DNAT batch is pending: retry the original appnet dnat apply command or run appnet init")

func (forward *DNATForward) validate() error {
	if err := forward.key().validate(); err != nil {
		return err
	}
	if !serviceName.MatchString(forward.Service) || forward.ContainerPort == 0 {
		return errors.New("DNAT requires a service name and a container port between 1 and 65535")
	}
	for _, name := range forward.ExcludeInterfaces {
		if len(name) == 0 || len(name) > 15 || name == "." || name == ".." || strings.ContainsAny(name, "/:\x00 \t\n\r\v\f") {
			return fmt.Errorf("invalid excluded interface name %q", name)
		}
	}
	forward.ExcludeInterfaces = slices.Clone(forward.ExcludeInterfaces)
	slices.Sort(forward.ExcludeInterfaces)
	forward.ExcludeInterfaces = slices.Compact(forward.ExcludeInterfaces)
	return nil
}

func (store *serviceStore) loadForwards() (map[forwardPort]DNATForward, error) {
	return store.loadDNATFile(dnatFile)
}

func (store *serviceStore) loadDNATFile(name string) (map[forwardPort]DNATForward, error) {
	data, err := readServiceFile(store.registryRoot, name)
	if err != nil {
		return nil, err
	}
	forwards, err := decodeForwards(data)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	return forwards, nil
}

func (store *serviceStore) checkPendingDNAT() error {
	if store.registryRoot == nil {
		return nil
	}
	_, err := store.registryRoot.Lstat(dnatPendingFile)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("inspect pending DNAT batch: %w", err)
	default:
		return errDNATPending
	}
}

func decodeForwards(data []byte) (map[forwardPort]DNATForward, error) {
	if data == nil {
		return nil, nil
	}
	decoder, err := viper.NewCodecRegistry().Decoder("toml")
	if err != nil {
		return nil, err
	}
	raw := make(map[string]any)
	if err := decoder.Decode(data, raw); err != nil {
		return nil, err
	}
	values, ok := raw["forwards"].(map[string]any)
	if len(raw) != 2 || raw["version"] != int64(dnatVersion) || !ok {
		return nil, errors.New("expected version = 1 and a forwards table")
	}
	forwards := make(map[forwardPort]DNATForward, len(values))
	for key, value := range values {
		protocol, port, _ := strings.Cut(key, ":")
		hostPort, portErr := strconv.ParseUint(port, 10, 16)
		fields, _ := value.(map[string]any)
		service, serviceOK := fields["service"].(string)
		containerPort, containerOK := fields["container_port"].(int64)
		exclude, hasExclude := fields["exclude_interfaces"]
		if portErr != nil || !serviceOK || !containerOK || containerPort < 1 || containerPort > 65535 ||
			len(fields) > 3 || len(fields) == 3 && !hasExclude {
			return nil, fmt.Errorf("invalid fields for DNAT mapping %q", key)
		}
		forward := DNATForward{Protocol: protocol, HostPort: uint16(hostPort), Service: service, ContainerPort: uint16(containerPort)}
		if hasExclude {
			names, ok := exclude.([]any)
			if !ok {
				return nil, fmt.Errorf("invalid excluded interfaces for DNAT mapping %q", key)
			}
			for _, item := range names {
				name, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("invalid excluded interface for DNAT mapping %q", key)
				}
				forward.ExcludeInterfaces = append(forward.ExcludeInterfaces, name)
			}
		}
		if err := forward.validate(); err != nil {
			return nil, fmt.Errorf("invalid DNAT mapping %q: %w", key, err)
		}
		if forward.key().String() != key {
			return nil, fmt.Errorf("invalid DNAT mapping key %q", key)
		}
		forwards[forward.key()] = forward
	}
	return forwards, nil
}

func (store *serviceStore) saveForwards(forwards map[forwardPort]DNATForward) error {
	return store.saveDNATFile(dnatFile, forwards)
}

func (store *serviceStore) saveDNATFile(name string, forwards map[forwardPort]DNATForward) error {
	values := make(map[string]map[string]any, len(forwards))
	for port, forward := range forwards {
		fields := map[string]any{"service": forward.Service, "container_port": forward.ContainerPort}
		if len(forward.ExcludeInterfaces) != 0 {
			fields["exclude_interfaces"] = forward.ExcludeInterfaces
		}
		values[port.String()] = fields
	}
	encoder, err := viper.NewCodecRegistry().Encoder("toml")
	if err != nil {
		return err
	}
	data, err := encoder.Encode(map[string]any{"version": dnatVersion, "forwards": values})
	if err != nil {
		return fmt.Errorf("encode DNAT registry: %w", err)
	}
	if err := atomicfile.Write(store.registryRoot, name, data, 0o600, name == dnatFile); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}
