package network

import (
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestUsesResolvedStub(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("testing Linux resolv.conf symlinks on Windows requires symlink privileges")
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(dir, "stub-resolv.conf")
	resolvConf := filepath.Join(dir, "resolv.conf")
	if err := os.Symlink("stub-resolv.conf", resolvConf); err != nil {
		t.Fatal(err)
	}
	assertMode := func(want bool) {
		t.Helper()
		if usesStub, err := usesResolvedStub(resolvConf, stub); err != nil || usesStub != want {
			t.Errorf("usesResolvedStub() = %v, %v, want %v, nil", usesStub, err, want)
		}
	}
	assertMode(true) // The stub has not been written yet.
	data := []byte("nameserver 127.0.0.53\n")
	if err := os.WriteFile(stub, data, 0o644); err != nil {
		t.Fatal(err)
	}
	assertMode(true)
	if err := os.Remove(resolvConf); err != nil {
		t.Fatal(err)
	}
	assertMode(false)
	if err := os.WriteFile(resolvConf, data, 0o644); err != nil {
		t.Fatal(err)
	}
	assertMode(false) // A static file with the same contents is not stub mode.
	if err := os.Rename(resolvConf, filepath.Join(dir, "uplink-resolv.conf")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("uplink-resolv.conf", resolvConf); err != nil {
		t.Fatal(err)
	}
	assertMode(false)
}

func TestInitializeResolvedDNS(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "resolved.conf.d")
	restart := expectedCommand{invocation: "systemctl restart systemd-resolved.service"}
	mainPID := expectedCommand{invocation: "systemctl show --property=MainPID --value systemd-resolved.service", output: "237\n"}
	const socketsCommand = "ss -H -4 -lntup sport = :53"
	const gatewayUDP = `udp UNCONN 0 0 10.201.55.1:53 0.0.0.0:* users:(("systemd-resolve",pid=237,fd=18))`
	const gatewayTCP = `tcp LISTEN 0 4096 10.201.55.1:53 0.0.0.0:* users:(("systemd-resolve",pid=237,fd=19))`
	ready := expectedCommand{invocation: socketsCommand, output: gatewayUDP + "\n" + gatewayTCP + "\n"}
	wrongOwner := expectedCommand{invocation: socketsCommand, output: gatewayUDP + "\n" + strings.Replace(gatewayTCP, "pid=237,", "pid=2371,", 1) + "\n"}
	otherAddress := expectedCommand{invocation: socketsCommand, output: strings.ReplaceAll(ready.output, "10.201.55.1", "127.0.0.53")}
	restartErr := errors.New("restart failed")
	gateway := netip.MustParseAddr("10.201.55.1")
	dropIn := filepath.Join(dir, resolvedDropIn)
	if err := initializeResolvedDNS(t.Context(), []netip.Addr{gateway}, dir, expectCommands(t, []expectedCommand{{invocation: restart.invocation, err: restartErr}})); !errors.Is(err, restartErr) {
		t.Fatalf("initializeResolvedDNS() = %v, want %v", err, restartErr)
	}
	want := resolvedDropInPrefix + "10.201.55.1\n"
	if data, err := os.ReadFile(dropIn); err != nil || string(data) != want {
		t.Fatalf("drop-in = %q, %v, want %q, nil", data, err, want)
	}
	// The retry sees the saved configuration but still applies it if the listener is missing.
	if err := initializeResolvedDNS(t.Context(), []netip.Addr{gateway}, dir, expectCommands(t, []expectedCommand{mainPID, otherAddress, restart, mainPID, ready})); err != nil {
		t.Fatal(err)
	}
	if err := initializeResolvedDNS(t.Context(), []netip.Addr{gateway}, dir, expectCommands(t, []expectedCommand{mainPID, ready})); err != nil {
		t.Fatal(err)
	}
	if err := initializeResolvedDNS(t.Context(), []netip.Addr{gateway}, dir, expectCommands(t, []expectedCommand{mainPID, wrongOwner, restart, mainPID, wrongOwner})); err == nil || !strings.Contains(err.Error(), "not listening on both UDP and TCP") {
		t.Fatalf("initializeResolvedDNS() = %v, want a listener ownership error", err)
	}
	newGateway := netip.MustParseAddr("10.201.56.1")
	newReady := expectedCommand{invocation: socketsCommand, output: strings.ReplaceAll(ready.output, "10.201.55.1", newGateway.String())}
	newReady.output = ready.output + newReady.output
	if err := initializeResolvedDNS(t.Context(), []netip.Addr{gateway, newGateway}, dir, expectCommands(t, []expectedCommand{restart, mainPID, newReady})); err != nil {
		t.Fatal(err)
	}
	want = resolvedDropInPrefix + "10.201.55.1\n" + resolvedExtra + "10.201.56.1\n"
	if data, err := os.ReadFile(dropIn); err != nil || string(data) != want {
		t.Fatalf("drop-in = %q, %v, want %q, nil", data, err, want)
	}
	if err := reconcileResolvedDNS(t.Context(), []netip.Addr{gateway}, []netip.Addr{newGateway}, dir,
		expectCommands(t, []expectedCommand{mainPID, newReady, restart, mainPID, ready})); err != nil {
		t.Fatal(err)
	}
	if err := reconcileResolvedDNS(t.Context(), nil, []netip.Addr{gateway}, dir,
		expectCommands(t, []expectedCommand{mainPID, ready, {invocation: restart.invocation, err: restartErr}})); !errors.Is(err, restartErr) {
		t.Fatalf("last listener removal returned %v, want %v", err, restartErr)
	}
	if err := reconcileResolvedDNS(t.Context(), nil, []netip.Addr{gateway}, dir,
		expectCommands(t, []expectedCommand{mainPID, ready, restart, mainPID, otherAddress})); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dropIn); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("last listener removal should delete the drop-in, stat returned %v", err)
	}
	adminConfig := "[Resolve]\nDNSStubListenerExtra=10.201.57.1\n"
	if err := os.WriteFile(dropIn, []byte(adminConfig), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := initializeResolvedDNS(t.Context(), []netip.Addr{gateway}, dir, expectCommands(t, nil)); err == nil || !strings.Contains(err.Error(), "not managed by Appnet") {
		t.Fatalf("initializeResolvedDNS() = %v, want a drop-in ownership error", err)
	}
	if data, err := os.ReadFile(dropIn); err != nil || string(data) != adminConfig {
		t.Fatalf("drop-in = %q, %v, want %q, nil", data, err, adminConfig)
	}
}
