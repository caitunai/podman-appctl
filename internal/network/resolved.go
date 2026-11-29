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
)

const (
	resolvedUnit         = "systemd-resolved.service"
	resolvedDropIn       = "60-appnet-dns.conf"
	resolvedDropInPrefix = "# Managed by Appnet.\n[Resolve]\nDNSStubListenerExtra="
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

func initializeResolvedDNS(ctx context.Context, gateway netip.Addr, directory string, run commandRunner) error {
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return fmt.Errorf("create resolved configuration directory: %w", err)
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return fmt.Errorf("open resolved configuration directory: %w", err)
	}
	defer func() { _ = root.Close() }()
	changed, err := writeResolvedDropIn(root, gateway)
	if err != nil {
		return fmt.Errorf("write %q: %w", filepath.Join(directory, resolvedDropIn), err)
	}
	if !changed {
		ready, err := resolvedListening(ctx, gateway, run)
		if err != nil || ready {
			return err
		}
	}
	if _, err := run(ctx, "systemctl", "restart", resolvedUnit); err != nil {
		return err
	}
	ready, err := resolvedListening(ctx, gateway, run)
	if err != nil {
		return err
	}
	if !ready {
		return fmt.Errorf("%s is not listening on both UDP and TCP at %s:53", resolvedUnit, gateway)
	}
	return nil
}

func writeResolvedDropIn(root *os.Root, gateway netip.Addr) (bool, error) {
	want := resolvedDropInPrefix + gateway.String() + "\n"
	info, err := root.Lstat(resolvedDropIn)
	if errors.Is(err, os.ErrNotExist) {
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
	previousGateway, managed := strings.CutPrefix(current, resolvedDropInPrefix)
	previousGateway, complete := strings.CutSuffix(previousGateway, "\n")
	if addr, err := netip.ParseAddr(previousGateway); !managed || !complete || err != nil || !addr.Is4() {
		return false, errors.New("existing drop-in is not managed by Appnet")
	}
	err = atomicfile.Write(root, resolvedDropIn, []byte(want), 0o644, true)
	return err == nil, err
}

func resolvedListening(ctx context.Context, gateway netip.Addr, run commandRunner) (bool, error) {
	output, err := run(ctx, "systemctl", "show", "--property=MainPID", "--value", resolvedUnit)
	if err != nil {
		return false, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(output)))
	if err != nil || pid < 0 {
		return false, fmt.Errorf("unexpected MainPID for %s: %q", resolvedUnit, output)
	}
	if pid == 0 {
		return false, nil
	}
	output, err = run(ctx, "ss", "-H", "-4", "-lntup", "sport = :53")
	if err != nil {
		return false, err
	}
	endpoint := net.JoinHostPort(gateway.String(), "53")
	owner := ",pid=" + strconv.Itoa(pid) + ","
	var udp, tcp bool
	for line := range strings.Lines(string(output)) {
		fields := strings.Fields(line)
		if len(fields) < 6 || fields[4] != endpoint || !strings.Contains(line, owner) {
			continue
		}
		switch fields[0] {
		case "udp":
			udp = true
		case "tcp":
			tcp = true
		}
	}
	return udp && tcp, nil
}
