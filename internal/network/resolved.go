package network

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/caitunai/appnet/internal/atomicfile"
	"github.com/caitunai/appnet/internal/config"
)

const (
	resolvedUnit         = "systemd-resolved.service"
	resolvedDirectory    = "/etc/systemd/resolved.conf.d"
	resolvedDropIn       = "60-appnet-dns.conf"
	resolvedDropInHeader = "# Managed by Appnet.\n[Resolve]\n"
	resolvedExtra        = "DNSStubListenerExtra="
	resolvedDropInPrefix = resolvedDropInHeader + resolvedExtra
)

func usesResolvedStub(resolvConf, stub string) (bool, error) {
	target, err := filepath.EvalSymlinks(resolvConf)
	if err == nil {
		return target == stub, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("resolve DNS configuration path %q: %w", resolvConf, err)
	}
	// The direct link identifies stub mode even before resolved creates the file at boot.
	target, err = os.Readlink(resolvConf)
	if err != nil {
		return false, nil
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(resolvConf), target)
	}
	return filepath.Clean(target) == stub, nil
}

func initializeResolvedDNS(ctx context.Context, gateways []netip.Addr, directory string, run commandRunner) error {
	return reconcileResolvedDNS(ctx, gateways, nil, directory, run)
}

func bridgeGateways(networks config.HostNetworks) []netip.Addr {
	gateways := make([]netip.Addr, 0, len(networks))
	for _, host := range networks {
		gateways = append(gateways, host.Gateway.Addr())
	}
	return gateways
}

func removeBridgeDNS(ctx context.Context, gateway netip.Addr, remaining config.HostNetworks, run commandRunner) error {
	if _, err := os.Lstat(filepath.Join(resolvedDirectory, resolvedDropIn)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return reconcileResolvedDNS(ctx, bridgeGateways(remaining), []netip.Addr{gateway}, resolvedDirectory, run)
}

func reconcileResolvedDNS(ctx context.Context, gateways, retired []netip.Addr, directory string, run commandRunner) error {
	if len(gateways) != 0 {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			return fmt.Errorf("create resolved configuration directory: %w", err)
		}
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return fmt.Errorf("open resolved configuration directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	changed, err := writeResolvedDropIn(root, gateways)
	if err != nil {
		return fmt.Errorf("write %q: %w", filepath.Join(directory, resolvedDropIn), err)
	}
	ready := false
	if !changed || len(retired) != 0 {
		ready, err = resolvedListening(ctx, gateways, run, retired...)
		if err != nil {
			return err
		}
	}
	if !ready {
		if _, err := run(ctx, "systemctl", "restart", resolvedUnit); err != nil {
			return err
		}
		ready, err = resolvedListening(ctx, gateways, run, retired...)
		if err != nil {
			return err
		}
		if !ready {
			return fmt.Errorf("%s is not listening on both UDP and TCP port 53 at the configured gateways %v or still listening at removed gateways %v", resolvedUnit, gateways, retired)
		}
	}
	if len(gateways) == 0 {
		// Keep the managed file until the previous sockets are confirmed closed so a retry can reconcile it.
		if err := root.Remove(resolvedDropIn); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove resolved drop-in: %w", err)
		}
	}
	return nil
}

func writeResolvedDropIn(root *os.Root, gateways []netip.Addr) (bool, error) {
	var desired strings.Builder
	desired.WriteString(resolvedDropInHeader)
	for _, gateway := range gateways {
		fmt.Fprintf(&desired, "%s%s\n", resolvedExtra, gateway)
	}
	want := desired.String()
	info, err := root.Lstat(resolvedDropIn)
	if errors.Is(err, os.ErrNotExist) {
		if len(gateways) == 0 {
			return false, nil
		}
		err = atomicfile.Write(root, resolvedDropIn, []byte(want), 0o644, false)
		return err == nil, err
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, errors.New("existing drop-in is not a regular file")
	}
	data, err := root.ReadFile(resolvedDropIn)
	if err != nil {
		return false, err
	}
	current := string(data)
	if current == want {
		return false, nil
	}
	if _, err := parseResolvedGateways(current); err != nil {
		return false, err
	}
	err = atomicfile.Write(root, resolvedDropIn, []byte(want), 0o644, true)
	return err == nil, err
}

func parseResolvedGateways(contents string) ([]netip.Addr, error) {
	previous, managed := strings.CutPrefix(contents, resolvedDropInHeader)
	if !managed || (previous != "" && !strings.HasSuffix(previous, "\n")) {
		return nil, errors.New("existing drop-in is not managed by Appnet")
	}
	var gateways []netip.Addr
	for line := range strings.Lines(previous) {
		value, extra := strings.CutPrefix(strings.TrimSuffix(line, "\n"), resolvedExtra)
		addr, err := netip.ParseAddr(value)
		if !extra || err != nil || !addr.Is4() {
			return nil, errors.New("existing drop-in is not managed by Appnet")
		}
		gateways = append(gateways, addr)
	}
	return gateways, nil
}

func resolvedListening(ctx context.Context, gateways []netip.Addr, run commandRunner, retired ...netip.Addr) (bool, error) {
	endpoints, err := resolvedSocketProtocols(ctx, run)
	if err != nil {
		return false, err
	}
	for _, gateway := range retired {
		if endpoints[net.JoinHostPort(gateway.String(), "53")] != 0 {
			return false, nil
		}
	}
	for _, gateway := range gateways {
		if endpoints[net.JoinHostPort(gateway.String(), "53")] != resolvedUDP|resolvedTCP {
			return false, nil
		}
	}
	return true, nil
}

const (
	resolvedUDP = 1 << iota
	resolvedTCP
)

func resolvedListenerState(sockets map[string]uint8, gateway netip.Addr) (state string, tcp, udp *bool) {
	protocols := sockets[netip.AddrPortFrom(gateway, 53).String()]
	state = "not_ready"
	if protocols == resolvedUDP|resolvedTCP {
		state = "ready"
	}
	return state, new(protocols&resolvedTCP != 0), new(protocols&resolvedUDP != 0)
}

func resolvedSocketProtocols(ctx context.Context, run commandRunner) (map[string]uint8, error) {
	output, err := run(ctx, "systemctl", "show", "--property=MainPID", "--value", resolvedUnit)
	if err != nil {
		return nil, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(output)))
	if err != nil || pid < 0 {
		return nil, fmt.Errorf("unexpected MainPID for %s: %q", resolvedUnit, output)
	}
	if pid == 0 {
		return nil, nil
	}
	output, err = run(ctx, "ss", "-H", "-4", "-lntup", "sport = :53")
	if err != nil {
		return nil, err
	}
	endpoints := make(map[string]uint8)
	owner := ",pid=" + strconv.Itoa(pid) + ","
	for line := range strings.Lines(string(output)) {
		fields := strings.Fields(line)
		if len(fields) < 6 || !strings.Contains(line, owner) {
			continue
		}
		switch fields[0] {
		case "udp":
			endpoints[fields[4]] |= resolvedUDP
		case "tcp":
			endpoints[fields[4]] |= resolvedTCP
		}
	}
	return endpoints, nil
}
