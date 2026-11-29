package config

import (
	"errors"
	"fmt"
	"io"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/viper"
	"golang.org/x/sys/unix"
)

const schemaVersion = 1

const (
	// DefaultBridgeGroup identifies bridges created with the original default settings.
	DefaultBridgeGroup = 1095782478
	// DefaultVethGroup identifies host veths created with the original default settings.
	DefaultVethGroup  = 1095782486
	defaultVethPrefix = "ap"
)

var vethPrefixPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,2}$`)

type hostConfig struct {
	Version int64        `mapstructure:"version"`
	Host    hostSettings `mapstructure:"host"`
}

type hostSettings struct {
	Bridge       string `mapstructure:"bridge"`
	BridgeGroup  int64  `mapstructure:"bridge_group"`
	VethGroup    int64  `mapstructure:"veth_group"`
	VethPrefix   string `mapstructure:"veth_prefix"`
	Subnet       string `mapstructure:"subnet"`
	Gateway      string `mapstructure:"gateway"`
	LANInterface string `mapstructure:"lan_interface"`
	LANAddress   string `mapstructure:"lan_address"`
}

// HostNetwork contains the validated settings used by host network operations.
type HostNetwork struct {
	Bridge       string
	BridgeGroup  uint32
	VethGroup    uint32
	VethPrefix   string
	Subnet       netip.Prefix
	Gateway      netip.Prefix
	LANInterface string
	LANAddress   netip.Addr
}

// LoadHost reads the active configuration from the root-owned configuration directory.
func LoadHost() (HostNetwork, error) {
	dir := filepath.Dir(DefaultPath)
	info, err := os.Lstat(dir)
	if err != nil {
		return HostNetwork{}, fmt.Errorf("inspect host configuration directory %q: %w", dir, err)
	}
	if !info.IsDir() || !protected(info, 0) {
		return HostNetwork{}, fmt.Errorf("host configuration directory %q must be owned by root and writable only by root", dir)
	}
	return loadHost(DefaultPath, true)
}

// Validate checks a host TOML file without reading or changing host network state.
func Validate(path string) error {
	_, err := loadHost(path, false)
	return err
}

func loadHost(path string, active bool) (HostNetwork, error) {
	// Nonblocking open lets us reject named pipes without waiting for a writer.
	flags := os.O_RDONLY | unix.O_NONBLOCK
	if active {
		flags |= unix.O_NOFOLLOW
	}
	file, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return HostNetwork{}, fmt.Errorf("open host configuration %q: %w", path, err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return HostNetwork{}, fmt.Errorf("inspect host configuration %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return HostNetwork{}, fmt.Errorf("host configuration %q must be a regular file", path)
	}
	if active && !protected(info, 0) {
		return HostNetwork{}, fmt.Errorf("host configuration %q must be owned by root and writable only by root", path)
	}

	settings, err := decodeHostConfig(file, path)
	if err != nil {
		return HostNetwork{}, err
	}
	host, err := settings.Host.network()
	if err != nil {
		return HostNetwork{}, fmt.Errorf("validate host configuration %q: %w", path, err)
	}
	return host, nil
}

func decodeHostConfig(contents io.Reader, path string) (hostConfig, error) {
	loader := viper.NewWithOptions(viper.WithDecoderRegistry(hostTOMLRegistry{viper.NewCodecRegistry()}))
	loader.SetConfigType("toml")
	loader.SetDefault("host.bridge_group", int64(DefaultBridgeGroup))
	loader.SetDefault("host.veth_group", int64(DefaultVethGroup))
	loader.SetDefault("host.veth_prefix", defaultVethPrefix)
	if err := loader.ReadConfig(contents); err != nil {
		return hostConfig{}, fmt.Errorf("read TOML configuration %q: %w", path, err)
	}

	var config hostConfig
	if err := loader.UnmarshalExact(&config); err != nil {
		return hostConfig{}, fmt.Errorf("decode host configuration %q: %w", path, err)
	}
	if config.Version != schemaVersion {
		return hostConfig{}, fmt.Errorf("configuration %q has unsupported version %d (supported version: %d)", path, config.Version, schemaVersion)
	}
	return config, nil
}

type hostTOMLRegistry struct {
	viper.DecoderRegistry
}

func (r hostTOMLRegistry) Decoder(format string) (viper.Decoder, error) {
	decoder, err := r.DecoderRegistry.Decoder(format)
	if err != nil {
		return nil, err
	}
	return hostTOMLDecoder{decoder}, nil
}

type hostTOMLDecoder struct {
	viper.Decoder
}

func (d hostTOMLDecoder) Decode(data []byte, values map[string]any) error {
	if err := d.Decoder.Decode(data, values); err != nil {
		return err
	}
	// Check the original TOML values before Viper folds keys, flattens empty tables,
	// or coerces scalar types during struct decoding.
	for key := range values {
		if key != "version" && key != "host" {
			return fmt.Errorf("unknown field %q", key)
		}
	}
	if _, ok := values["version"].(int64); !ok {
		return errors.New("version is required and must be an integer")
	}
	host, ok := values["host"].(map[string]any)
	if !ok {
		return errors.New("host is required and must be a table")
	}
	for key, value := range host {
		if key != strings.ToLower(key) {
			return fmt.Errorf("unknown field host.%s", key)
		}
		switch key {
		case "bridge_group", "veth_group":
			if _, ok := value.(int64); !ok {
				return fmt.Errorf("host.%s must be an integer", key)
			}
		default:
			if _, ok := value.(string); !ok {
				return fmt.Errorf("host.%s must be a string", key)
			}
		}
	}
	return nil
}

func (h hostSettings) network() (HostNetwork, error) {
	issues := []error{
		validateInterface("host.bridge", h.Bridge),
		validateInterface("host.lan_interface", h.LANInterface),
	}
	if h.Bridge != "" && h.Bridge == h.LANInterface {
		issues = append(issues, errors.New("host.bridge and host.lan_interface must differ"))
	}
	if strings.Contains(h.Bridge, "%") {
		issues = append(issues, errors.New("host.bridge must be a fixed name without '%'"))
	}
	if h.BridgeGroup <= 0 || h.BridgeGroup > math.MaxInt32 {
		issues = append(issues, errors.New("host.bridge_group must be between 1 and 2147483647"))
	}
	if h.VethGroup <= 0 || h.VethGroup > math.MaxInt32 {
		issues = append(issues, errors.New("host.veth_group must be between 1 and 2147483647"))
	}
	if !vethPrefixPattern.MatchString(h.VethPrefix) {
		issues = append(issues, errors.New("host.veth_prefix must contain one to three ASCII letters or digits and start with a letter"))
	}

	subnet, err := netip.ParsePrefix(h.Subnet)
	validSubnet := err == nil && subnet.Addr().Is4() && subnet.Bits() <= 30 && subnet == subnet.Masked()
	switch {
	case h.Subnet == "":
		issues = append(issues, errors.New("host.subnet is required"))
	case !validSubnet:
		issues = append(issues, errors.New("host.subnet must be an IPv4 network prefix with room for a gateway and a container"))
	}

	gateway, err := netip.ParseAddr(h.Gateway)
	switch {
	case h.Gateway == "":
		issues = append(issues, errors.New("host.gateway is required"))
	case err != nil || !gateway.Is4() || !gateway.IsGlobalUnicast():
		issues = append(issues, errors.New("host.gateway must be a unicast IPv4 address"))
	case validSubnet && (!subnet.Contains(gateway) || gateway == subnet.Addr() || !subnet.Contains(gateway.Next())):
		issues = append(issues, errors.New("host.gateway must be a usable address inside host.subnet"))
	}

	lan, err := netip.ParseAddr(h.LANAddress)
	switch {
	case h.LANAddress == "":
		issues = append(issues, errors.New("host.lan_address is required"))
	case err != nil || !lan.Is4() || !lan.IsGlobalUnicast():
		issues = append(issues, errors.New("host.lan_address must be a unicast IPv4 address without a prefix"))
	case validSubnet && subnet.Contains(lan):
		issues = append(issues, errors.New("host.lan_address must be outside host.subnet"))
	}

	if err := errors.Join(issues...); err != nil {
		return HostNetwork{}, err
	}
	return HostNetwork{
		Bridge:       h.Bridge,
		BridgeGroup:  uint32(h.BridgeGroup),
		VethGroup:    uint32(h.VethGroup),
		VethPrefix:   h.VethPrefix,
		Subnet:       subnet,
		Gateway:      netip.PrefixFrom(gateway, subnet.Bits()),
		LANInterface: h.LANInterface,
		LANAddress:   lan,
	}, nil
}

func validateInterface(field, name string) error {
	if name == "" {
		return fmt.Errorf("%s is required", field)
	}
	if len(name) > 15 || name == "." || name == ".." || strings.ContainsAny(name, "/:\x00 \t\n\r\v\f") {
		return fmt.Errorf("%s must be a valid Linux interface name of at most 15 bytes", field)
	}
	return nil
}
