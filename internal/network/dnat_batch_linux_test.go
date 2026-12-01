package network

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDNATBatchPlansAndRetriesMixedChanges(t *testing.T) {
	entries := map[string]Registration{
		"web": {OwnerUID: 1000},
		"dns": {OwnerUID: 1000},
		"other": {OwnerUID: 1001},
	}
	web := DNATForward{Service: "web", Protocol: "tcp", HostPort: 18080, ContainerPort: 80, ExcludeInterfaces: []string{"eth1", "eth2"}}
	old := DNATForward{Service: "web", Protocol: "tcp", HostPort: 18081, ContainerPort: 81}
	untouched := DNATForward{Service: "other", Protocol: "tcp", HostPort: 18090, ContainerPort: 90}
	current := map[forwardPort]DNATForward{web.key(): web, old.key(): old, untouched.key(): untouched}
	replacement := web
	replacement.ContainerPort = 8080
	dns := DNATForward{Service: "dns", Protocol: "udp", HostPort: 18080, ContainerPort: 53}
	expectedWeb := web
	expectedWeb.ExcludeInterfaces = []string{"eth2", "eth1", "eth1"}
	batch := DNATBatch{Add: []DNATForward{replacement, dns}, Remove: []DNATForward{old, expectedWeb}}

	next, result, err := planDNATBatch(1000, entries, current, batch)
	if err != nil || result != (DNATBatchResult{Version: 1, Added: 1, Updated: 1, Removed: 1}) {
		t.Fatalf("planDNATBatch() = %+v, %v", result, err)
	}
	want := map[forwardPort]DNATForward{replacement.key(): replacement, dns.key(): dns, untouched.key(): untouched}
	if !maps.EqualFunc(next, want, sameDNATForward) || len(current) != 3 || !sameDNATForward(current[web.key()], web) {
		t.Fatalf("planned = %+v, original = %+v", next, current)
	}
	retry, result, err := planDNATBatch(1000, entries, next, batch)
	if err != nil || result != (DNATBatchResult{Version: 1}) || !maps.EqualFunc(retry, next, sameDNATForward) {
		t.Fatalf("retry = %+v, %+v, %v", retry, result, err)
	}
}

func TestDNATBatchRejectsConflictsAndUnauthorizedMappings(t *testing.T) {
	web := DNATForward{Service: "web", Protocol: "tcp", HostPort: 18080, ContainerPort: 80, ExcludeInterfaces: []string{"eth1"}}
	expected := web
	expected.ExcludeInterfaces = nil
	other := DNATForward{Service: "other", Protocol: "tcp", HostPort: 18081, ContainerPort: 81}
	valid := DNATForward{Service: "web", Protocol: "udp", HostPort: 15353, ContainerPort: 53}
	entries := map[string]Registration{"web": {OwnerUID: 1000}, "other": {OwnerUID: 1001}}
	current := map[forwardPort]DNATForward{web.key(): web, other.key(): other}
	for _, test := range []struct {
		name  string
		batch DNATBatch
		want  string
	}{
		{name: "change exclusions without an expected mapping", batch: DNATBatch{Add: []DNATForward{valid, expected}}, want: "already registered"},
		{name: "withdraw with mismatched exclusions", batch: DNATBatch{Add: []DNATForward{valid}, Remove: []DNATForward{expected}}, want: "does not match"},
		{name: "replace a missing port", batch: DNATBatch{Add: []DNATForward{valid}, Remove: []DNATForward{valid}}, want: "does not match"},
		{name: "duplicate addition", batch: DNATBatch{Add: []DNATForward{valid, valid}}, want: "duplicate host port"},
		{name: "withdraw another UID's mapping", batch: DNATBatch{Add: []DNATForward{valid}, Remove: []DNATForward{other}}, want: "not authorized"},
		{name: "add to another UID's service", batch: DNATBatch{Add: []DNATForward{valid, other}}, want: "not authorized"},
	} {
		t.Run(test.name, func(t *testing.T) {
			next, _, err := planDNATBatch(1000, entries, current, test.batch)
			if err == nil || !strings.Contains(err.Error(), test.want) || next != nil {
				t.Fatalf("planDNATBatch() = %+v, %v, want %q", next, err, test.want)
			}
			if len(current) != 2 || !sameDNATForward(current[web.key()], web) || !sameDNATForward(current[other.key()], other) {
				t.Fatalf("failed batch changed the registry snapshot: %+v", current)
			}
		})
	}
}

func TestDelegatedDNATChecksHostPortsBeforePublishing(t *testing.T) {
	privileged := DNATForward{Service: "web", Protocol: "tcp", HostPort: 443, ContainerPort: 8443}
	desired := map[forwardPort]DNATForward{privileged.key(): privileged}
	if err := checkDelegatedDNATPorts(t.Context(), expectCommands(t, nil), 1000, nil, desired); err == nil || !strings.Contains(err.Error(), "sudo env -u SUDO_UID") {
		t.Fatalf("expected administrator invocation for a privileged host port, got %v", err)
	}
	if err := checkDelegatedDNATPorts(t.Context(), expectCommands(t, nil), 0, nil, desired); err != nil {
		t.Fatalf("administrator port was rejected: %v", err)
	}
	if err := checkDelegatedDNATPorts(t.Context(), expectCommands(t, nil), 1000, desired, desired); err != nil {
		t.Fatalf("idempotent retry of an existing mapping was rejected: %v", err)
	}
	forward := DNATForward{Service: "web", Protocol: "tcp", HostPort: 18080, ContainerPort: 8080}
	commands := []expectedCommand{{invocation: "ss -H -lntu", output: "tcp LISTEN 0 4096 [::]:18080 [::]:*\n"}}
	if err := checkDelegatedDNATPorts(t.Context(), expectCommands(t, commands), 1000, nil, map[forwardPort]DNATForward{forward.key(): forward}); err == nil {
		t.Fatal("delegated caller was allowed to redirect an occupied host port")
	}
	forward.Protocol = "udp"
	if err := checkDelegatedDNATPorts(t.Context(), expectCommands(t, commands), 1000, nil, map[forwardPort]DNATForward{forward.key(): forward}); err != nil {
		t.Fatalf("available UDP port was rejected: %v", err)
	}
}

func TestDNATBatchRecoveryKeepsOldRegistryUntilRulesSucceed(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires root-owned registry files")
	}
	directory := t.TempDir()
	store, err := openServiceStore(filepath.Join(directory, "registry"), filepath.Join(directory, "runtime"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.close)
	web := DNATForward{Service: "web", Protocol: "tcp", HostPort: 18080, ContainerPort: 80}
	if err := store.saveForwards(map[forwardPort]DNATForward{web.key(): web}); err != nil {
		t.Fatal(err)
	}
	if err := store.saveDNATFile(dnatPendingFile, nil); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("nft transaction failed")
	const listing = "table ip appnet_dnat {\n\tcomment \"Managed by Appnet\"\n}"
	nftCommands := []expectedCommand{
		{invocation: "nft -j -a list tables ip", output: `{"nftables":[{"table":{"family":"ip","name":"appnet_dnat","handle":8}}]}`},
		{invocation: "nft -n -s -y list table ip appnet_dnat", output: listing},
		{invocation: "nft delete table ip handle 8;", err: failure},
	}
	if err := store.finishDNATBatch(t.Context(), expectCommands(t, nftCommands), dnatPlan{}); !errors.Is(err, failure) || !errors.Is(err, errDNATPending) {
		t.Fatalf("finishDNATBatch() = %v, want failure with a pending batch", err)
	}
	if current, err := store.loadForwards(); err != nil || !sameDNATForward(current[web.key()], web) {
		t.Fatalf("committed registry = %+v, %v", current, err)
	}
	if err := store.checkPendingDNAT(); !errors.Is(err, errDNATPending) {
		t.Fatalf("checkPendingDNAT() = %v", err)
	}
	nftCommands[2].err = nil
	if err := store.initializeDNAT(t.Context(), nil, expectCommands(t, nftCommands)); err != nil {
		t.Fatal(err)
	}
	if current, err := store.loadForwards(); err != nil || len(current) != 0 {
		t.Fatalf("recovered registry = %+v, %v", current, err)
	}
	if err := store.checkPendingDNAT(); err != nil {
		t.Fatal(err)
	}
}
