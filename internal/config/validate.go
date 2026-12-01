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

	"github.com/caitunai/appnet/internal/identity"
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
	Version int64            `mapstructure:"version"`
	Host    hostSettings     `mapstructure:"host"`
	Bridges []bridgeSettings `mapstructure:"bridges"`
}

type bridgeSettings struct {
	Bridge       string `mapstructure:"bridge"`
	OwnerUID     int64  `mapstructure:"owner_uid"`
	Subnet       string `mapstructure:"subnet"`
	Gateway      string `mapstructure:"gateway"`
	LANInterface string `mapstructure:"lan_interface"`
	LANAddress   string `mapstructure:"lan_address"`
}

type hostSettings struct {
	BridgeDisabled bool   `mapstructure:"bridge_disabled"`
	Bridge         string `mapstructure:"bridge"`
	OwnerUID       int64  `mapstructure:"owner_uid"`
	BridgeGroup    int64  `mapstructure:"bridge_group"`
	VethGroup      int64  `mapstructure:"veth_group"`
	VethPrefix     string `mapstructure:"veth_prefix"`
	Subnet         string `mapstructure:"subnet"`
	Gateway        string `mapstructure:"gateway"`
	LANInterface   string `mapstructure:"lan_interface"`
	LANAddress     string `mapstructure:"lan_address"`
}

// HostNetwork contains the validated settings used by host network operations.
type HostNetwork struct {
	Primary      bool
	Bridge       string
	OwnerUID     uint32
	BridgeGroup  uint32
	VethGroup    uint32
	VethPrefix   string
	Subnet       netip.Prefix
	Gateway      netip.Prefix
	LANInterface string
	LANAddress   netip.Addr
}

// HostNetworks contains the configured bridges, with the default first if present.
type HostNetworks []HostNetwork

// Bridge returns the named bridge. An empty name selects the default bridge.
func (networks HostNetworks) Bridge(name string) (HostNetwork, error) {
	for _, network := range networks {
		if name == "" && network.Primary || name != "" && network.Bridge == name {
			return network, nil
		}
	}
	if name == "" {
		return HostNetwork{}, errors.New("no default Appnet bridge is configured, specify --bridge")
	}
	return HostNetwork{}, fmt.Errorf("bridge %q is not configured for Appnet", name)
}

// LoadNetworks reads the active configuration from the root-owned configuration directory.
func LoadNetworks() (HostNetworks, error) {
	dir := filepath.Dir(DefaultPath)
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("inspect host configuration directory %q: %w", dir, err)
	}
	if !info.IsDir() || !protected(info, 0) {
		return nil, fmt.Errorf("host configuration directory %q must be owned by root and writable only by root", dir)
	}
	return loadNetworks(DefaultPath, true)
}

// Validate checks a host TOML file without reading or changing host network state.
func Validate(path string) error {
	if os.Geteuid() == 0 {
		uid, err := identity.PrivilegedUID()
		if err != nil {
			return err
		}
		if uid != 0 {
			return errors.New("validate an explicit configuration file without sudo")
		}
	}
	_, err := loadNetworks(path, false)
	return err
}

func loadHost(path string, active bool) (HostNetwork, error) {
	networks, err := loadNetworks(path, active)
	if err != nil {
		return HostNetwork{}, err
	}
	return networks.Bridge("")
}

func loadNetworks(path string, active bool) (HostNetworks, error) {
	// Nonblocking open lets us reject named pipes without waiting for a writer.
	flags := os.O_RDONLY | unix.O_NONBLOCK
	if active {
		flags |= unix.O_NOFOLLOW
	}
	file, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return nil, fmt.Errorf("open host configuration %q: %w", path, err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("inspect host configuration %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("host configuration %q must be a regular file", path)
	}
	if active && !protected(info, 0) {
		return nil, fmt.Errorf("host configuration %q must be owned by root and writable only by root", path)
	}

	settings, err := decodeHostConfig(file, path)
	if err != nil {
		return nil, err
	}
	networks, err := settings.networks()
	if err != nil {
		return nil, fmt.Errorf("validate host configuration %q: %w", path, err)
	}
	return networks, nil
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
		if key != "version" && key != "host" && key != "bridges" {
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
		case "bridge_disabled":
			if _, ok := value.(bool); !ok {
				return errors.New("host.bridge_disabled must be a boolean")
			}
		case "bridge_group", "veth_group", "owner_uid":
			if _, ok := value.(int64); !ok {
				return fmt.Errorf("host.%s must be an integer", key)
			}
		default:
			if _, ok := value.(string); !ok {
				return fmt.Errorf("host.%s must be a string", key)
			}
		}
	}
	if raw, exists := values["bridges"]; exists {
		bridges, ok := raw.([]any)
		if !ok {
			return errors.New("bridges must be an array of tables")
		}
		for _, bridge := range bridges {
			fields, ok := bridge.(map[string]any)
			if !ok {
				return errors.New("each additional bridge must be a table")
			}
			for _, key := range []string{"bridge", "subnet", "gateway"} {
				if _, ok := fields[key].(string); !ok {
					return fmt.Errorf("bridges.%s is required and must be a string", key)
				}
			}
			_, hasInterface := fields["lan_interface"]
			_, hasAddress := fields["lan_address"]
			if hasInterface != hasAddress {
				return errors.New("bridges.lan_interface and bridges.lan_address must be set together")
			}
			for key, value := range fields {
				switch key {
				case "bridge", "subnet", "gateway":
				case "owner_uid":
					if _, ok := value.(int64); !ok {
						return errors.New("bridges.owner_uid must be an integer")
					}
				case "lan_interface", "lan_address":
					if text, ok := value.(string); !ok || text == "" {
						return fmt.Errorf("bridges.%s must be a non-empty string", key)
					}
				default:
					return fmt.Errorf("unknown field bridges.%s", key)
				}
			}
		}
	}
	return nil
}

func (settings hostConfig) networks() (HostNetworks, error) {
	var networks HostNetworks
	if settings.Host.BridgeDisabled {
		if settings.Host.Bridge != "" || settings.Host.Subnet != "" || settings.Host.Gateway != "" {
			return nil, errors.New("host.bridge, host.subnet and host.gateway must be omitted when the default bridge is disabled")
		}
		if settings.Host.OwnerUID != 0 {
			return nil, errors.New("host.owner_uid requires a default bridge")
		}
		if _, err := settings.Host.uplink(); err != nil {
			return nil, err
		}
	} else {
		primary, err := settings.Host.network()
		if err != nil {
			return nil, err
		}
		primary.Primary = true
		networks = append(networks, primary)
	}
	for _, bridge := range settings.Bridges {
		extra := settings.Host
		extra.Bridge, extra.Subnet, extra.Gateway = bridge.Bridge, bridge.Subnet, bridge.Gateway
		extra.OwnerUID = bridge.OwnerUID
		if bridge.LANInterface != "" || bridge.LANAddress != "" {
			extra.LANInterface, extra.LANAddress = bridge.LANInterface, bridge.LANAddress
		}
		network, err := extra.network()
		if err != nil {
			return nil, fmt.Errorf("bridge %q: %w", bridge.Bridge, err)
		}
		for _, existing := range networks {
			if existing.Bridge == network.Bridge {
				return nil, fmt.Errorf("duplicate bridge name %q", network.Bridge)
			}
			if existing.Subnet.Overlaps(network.Subnet) {
				return nil, fmt.Errorf("bridge %q subnet %s overlaps bridge %q subnet %s", network.Bridge, network.Subnet, existing.Bridge, existing.Subnet)
			}
		}
		networks = append(networks, network)
	}
	if len(networks) > 1 {
		for _, network := range networks {
			if strings.ContainsRune(network.Bridge, '"') || strings.HasSuffix(network.Bridge, "*") {
				return nil, fmt.Errorf("bridge %q cannot contain a double quote or end in '*' when bridge isolation is configured", network.Bridge)
			}
			for _, other := range networks {
				if network.Bridge == other.Bridge {
					continue
				}
				if network.LANInterface == other.Bridge {
					return nil, fmt.Errorf("bridge %q cannot use Appnet bridge %q as its LAN interface", network.Bridge, other.Bridge)
				}
				if other.Subnet.Contains(network.LANAddress) {
					return nil, fmt.Errorf("LAN address %s of bridge %q overlaps bridge %q subnet %s", network.LANAddress, network.Bridge, other.Bridge, other.Subnet)
				}
			}
		}
	}
	return networks, nil
}

func (h hostSettings) network() (HostNetwork, error) {
	lan, lanErr := h.uplink()
	issues := []error{
		validateInterface("host.bridge", h.Bridge),
		lanErr,
	}
	if h.Bridge != "" && h.Bridge == h.LANInterface {
		issues = append(issues, errors.New("host.bridge and host.lan_interface must differ"))
	}
	if h.OwnerUID < 0 || h.OwnerUID >= math.MaxUint32 {
		issues = append(issues, errors.New("owner_uid must be between 0 and 4294967294"))
	}
	if strings.Contains(h.Bridge, "%") {
		issues = append(issues, errors.New("host.bridge must be a fixed name without '%'"))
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

	if validSubnet && subnet.Contains(lan) {
		issues = append(issues, errors.New("host.lan_address must be outside host.subnet"))
	}

	if err := errors.Join(issues...); err != nil {
		return HostNetwork{}, err
	}
	return HostNetwork{
		Bridge:       h.Bridge,
		OwnerUID:     uint32(h.OwnerUID),
		BridgeGroup:  uint32(h.BridgeGroup),
		VethGroup:    uint32(h.VethGroup),
		VethPrefix:   h.VethPrefix,
		Subnet:       subnet,
		Gateway:      netip.PrefixFrom(gateway, subnet.Bits()),
		LANInterface: h.LANInterface,
		LANAddress:   lan,
	}, nil
}

func (h hostSettings) uplink() (netip.Addr, error) {
	issues := []error{validateInterface("host.lan_interface", h.LANInterface)}
	if h.BridgeGroup <= 0 || h.BridgeGroup > math.MaxInt32 {
		issues = append(issues, errors.New("host.bridge_group must be between 1 and 2147483647"))
	}
	if h.VethGroup <= 0 || h.VethGroup > math.MaxInt32 {
		issues = append(issues, errors.New("host.veth_group must be between 1 and 2147483647"))
	}
	if !vethPrefixPattern.MatchString(h.VethPrefix) {
		issues = append(issues, errors.New("host.veth_prefix must contain one to three ASCII letters or digits and start with a letter"))
	}
	lan, err := netip.ParseAddr(h.LANAddress)
	if h.LANAddress == "" {
		issues = append(issues, errors.New("host.lan_address is required"))
	} else if err != nil || !lan.Is4() || !lan.IsGlobalUnicast() {
		issues = append(issues, errors.New("host.lan_address must be a unicast IPv4 address without a prefix"))
	}
	return lan, errors.Join(issues...)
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
