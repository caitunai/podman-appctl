package config

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"strconv"
	"strings"
	"testing"
)

func TestChooseHostDefaults(t *testing.T) {
	lan := hostInterface{
		name:      "ens18",
		up:        true,
		physical:  true,
		addresses: []netip.Prefix{netip.MustParsePrefix("172.17.37.116/24")},
	}
	virtual := hostInterface{
		name:      "podman0",
		up:        true,
		bridge:    true,
		addresses: []netip.Prefix{netip.MustParsePrefix("10.88.0.1/16")},
	}
	defaultRoute := ipv4Route{iface: "ens18", prefix: netip.MustParsePrefix("0.0.0.0/0"), metric: 100}
	standard := hostSettings{
		Subnet:       "10.201.116.0/24",
		Gateway:      "10.201.116.1",
		LANInterface: "ens18",
		LANAddress:   "172.17.37.116",
	}

	t.Run("sole physical uplink with no default route", func(t *testing.T) {
		if got := chooseHostDefaults([]hostInterface{lan, virtual}, nil, true); got != standard {
			t.Fatalf("defaults = %+v, want %+v", got, standard)
		}
	})
	t.Run("prefer lower metric and skip occupied subnet", func(t *testing.T) {
		routes := []ipv4Route{
			{iface: "podman0", prefix: netip.MustParsePrefix("0.0.0.0/0"), metric: 200},
			defaultRoute,
			{iface: "wg0", prefix: netip.MustParsePrefix("10.201.116.0/24")},
		}
		want := standard
		want.Subnet, want.Gateway = "10.201.117.0/24", "10.201.117.1"
		if got := chooseHostDefaults([]hostInterface{lan, virtual}, routes, true); got != want {
			t.Fatalf("defaults = %+v, want %+v", got, want)
		}
	})
	t.Run("reuse existing Appnet bridge", func(t *testing.T) {
		bridge := hostInterface{
			name:      defaultBridge,
			bridge:    true,
			addresses: []netip.Prefix{netip.MustParsePrefix("10.201.1.2/24")},
		}
		routes := []ipv4Route{
			defaultRoute,
			{iface: defaultBridge, prefix: netip.MustParsePrefix("10.201.1.0/24")},
		}
		want := standard
		want.Subnet, want.Gateway = "10.201.1.0/24", "10.201.1.2"
		if got := chooseHostDefaults([]hostInterface{lan, bridge}, routes, true); got != want {
			t.Fatalf("defaults = %+v, want %+v", got, want)
		}
	})
	t.Run("ambiguous default route", func(t *testing.T) {
		routes := []ipv4Route{
			defaultRoute,
			{iface: "podman0", prefix: defaultRoute.prefix, metric: defaultRoute.metric},
		}
		if got := chooseHostDefaults([]hostInterface{lan, virtual}, routes, true); got != (hostSettings{}) {
			t.Fatalf("unexpected defaults: %+v", got)
		}
	})
	t.Run("multiple addresses keep the interface only", func(t *testing.T) {
		multi := lan
		multi.addresses = []netip.Prefix{lan.addresses[0], netip.MustParsePrefix("172.17.37.119/24")}
		want := hostSettings{LANInterface: "ens18"}
		if got := chooseHostDefaults([]hostInterface{multi}, []ipv4Route{defaultRoute}, true); got != want {
			t.Fatalf("defaults = %+v, want %+v", got, want)
		}
	})
	t.Run("unknown routes leave the subnet blank", func(t *testing.T) {
		want := hostSettings{LANInterface: standard.LANInterface, LANAddress: standard.LANAddress}
		if got := chooseHostDefaults([]hostInterface{lan}, nil, false); got != want {
			t.Fatalf("defaults = %+v, want %+v", got, want)
		}
	})

	t.Run("fully occupied pool leaves the subnet blank", func(t *testing.T) {
		routes := []ipv4Route{{iface: "wg0", prefix: netip.MustParsePrefix("10.201.0.0/16")}}
		want := hostSettings{LANInterface: standard.LANInterface, LANAddress: standard.LANAddress}
		if got := chooseHostDefaults([]hostInterface{lan}, routes, true); got != want {
			t.Fatalf("defaults = %+v, want %+v", got, want)
		}
	})
}

func TestParseIPv4Routes(t *testing.T) {
	const table = `Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT
ens18 00000000 012511AC 0003 0 0 100 00000000 0 0 0
wg0 0074C90A 00000000 0001 0 0 50 00FFFFFF 0 0 0
`
	routes, err := parseIPv4Routes(strings.NewReader(table), binary.LittleEndian)
	if err != nil {
		t.Fatal(err)
	}
	if len(routes) != 2 || routes[0].metric != 100 || routes[0].prefix.String() != "0.0.0.0/0" || routes[1].prefix.String() != "10.201.116.0/24" {
		t.Fatalf("unexpected parsed routes: %+v", routes)
	}
}

func TestParseIPv4RoutesRetainsFieldErrors(t *testing.T) {
	const table = `Iface Destination Gateway Flags RefCnt Use Metric Mask MTU Window IRTT
ens18 invalid 012511AC 100000000 0 0 100 00000000 0 0 0
`
	_, err := parseIPv4Routes(strings.NewReader(table), binary.LittleEndian)
	if !errors.Is(err, strconv.ErrSyntax) || !errors.Is(err, strconv.ErrRange) {
		t.Fatalf("expected syntax and range errors, got %v", err)
	}
}
