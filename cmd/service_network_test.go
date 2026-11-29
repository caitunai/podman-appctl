package cmd

import (
	"encoding/json/v2"
	"io"
	"net/netip"
	"strings"
	"testing"

	"github.com/caitunai/appnet/internal/network"
)

func TestAttachRequiresAllRegistrationFlags(t *testing.T) {
	command := newAttachCommand()
	var stdout strings.Builder
	command.SetOut(&stdout)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"demo", "--project", "demo"})
	if err := command.Execute(); err == nil || !strings.Contains(err.Error(), "owner-uid") {
		t.Fatalf("expected incomplete registration error, got %v", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("unexpected stdout on error: %q", stdout.String())
	}
}

func TestServiceNetworkWritesOneJSONRecord(t *testing.T) {
	result := network.ServiceNetwork{
		Version: 1,
		Service: "demo",
		Registration: network.Registration{
			Project:       "example",
			OwnerUID:      1000,
			ContainerName: "demo",
			IPv4:          netip.MustParseAddr("10.201.55.20"),
		},
		HostInterface: "apabcde234567",
		Attached:      true,
	}
	var stdout strings.Builder
	if err := writeServiceNetwork(&stdout, result); err != nil {
		t.Fatal(err)
	}
	line, rest, found := strings.Cut(stdout.String(), "\n")
	if !found || rest != "" {
		t.Fatalf("expected exactly one JSON line, got %q", stdout.String())
	}
	var fields map[string]any
	if err := json.Unmarshal([]byte(line), &fields); err != nil {
		t.Fatal(err)
	}
	if fields["ipv4"] != "10.201.55.20" || fields["project"] != "example" || fields["attached"] != true || fields["registration_removed"] != false {
		t.Fatalf("unexpected network result: %s", line)
	}
}
