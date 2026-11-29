package network

import (
	"encoding/json/v2"
	"maps"
	"net/netip"
	"os"
	"strings"
	"testing"

	"github.com/caitunai/appnet/internal/config"
)

func TestServiceRegistryRoundTrip(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	entry := Registration{Project: "shop", OwnerUID: 1000, ContainerName: "backend", IPv4: netip.MustParseAddr("10.201.55.20")}
	store := serviceStore{registryRoot: root, entries: map[string]Registration{"Shop.backend": entry}}
	for range 2 {
		if err := store.saveRegistry(); err != nil {
			t.Fatal(err)
		}
		contents, err := root.ReadFile(registryFile)
		if err != nil {
			t.Fatal(err)
		}
		loaded, err := decodeRegistry(contents)
		if err != nil || !maps.Equal(loaded, store.entries) {
			t.Fatalf("decodeRegistry returned %v, %v for %q", loaded, err, contents)
		}
		clear(store.entries)
	}
}

func TestPodAndContainerRegistrationsRoundTrip(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	legacy := Registration{Project: "web", OwnerUID: 1000, ContainerName: "web", IPv4: netip.MustParseAddr("10.201.55.20")}
	pod := Registration{Project: "web", OwnerUID: 1000, PodName: "web", BridgeName: "br-backend", IPv4: netip.MustParseAddr("10.201.56.21")}
	store := serviceStore{registryRoot: root, entries: map[string]Registration{"legacy": legacy, "frontend": pod}}
	if err := store.saveRegistry(); err != nil {
		t.Fatal(err)
	}
	contents, err := root.ReadFile(registryFile)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := decodeRegistry(contents)
	if err != nil || !maps.Equal(loaded, store.entries) {
		t.Fatalf("decodeRegistry returned %v, %v for %q", loaded, err, contents)
	}
	duplicate := pod
	duplicate.IPv4 = netip.MustParseAddr("10.201.55.22")
	if err := checkRegistrationConflict(loaded, "duplicate", duplicate); err == nil {
		t.Fatal("accepted a duplicate pod registration")
	}
	duplicate.ContainerName = "web-container"
	if err := duplicate.validate("duplicate"); err == nil {
		t.Fatal("accepted both a pod and a container in one registration")
	}
}

func TestAttachmentRecordsPreserveOriginalVethGroup(t *testing.T) {
	const legacy = `{
		"backend": {
			"registration": {"project":"shop", "owner_uid":1000, "container_name":"backend", "ipv4":"10.201.55.20"},
			"container_id":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			"netns":{"device":4,"inode":9002}, "bridge":"br-app", "cidr":"10.201.55.20/24",
			"gateway":"10.201.55.1", "host_interface":"apabcde234567f"
		}
	}`
	loaded, err := decodeAttachments([]byte(legacy))
	if err != nil {
		t.Fatal(err)
	}
	current := loaded["backend"]
	if current.VethGroup != config.DefaultVethGroup {
		t.Fatalf("legacy veth group = %d, want %d", current.VethGroup, config.DefaultVethGroup)
	}
	current.VethGroup = 3201
	current.HostInterface = "V2abcde234567f"
	data, err := json.Marshal(map[string]attachment{"backend": current})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err = decodeAttachments(data)
	if err != nil {
		t.Fatal(err)
	}
	if loaded["backend"] != current {
		t.Fatalf("loaded attachment = %+v, want %+v", loaded["backend"], current)
	}
}

func TestServiceRegistryRejectsConflictsAndUnknownFields(t *testing.T) {
	const data = `version = 1
[services.backend]
project = "shop"
owner_uid = 1000
container_name = "backend"
ipv4 = "10.201.55.20"
`
	if _, err := decodeRegistry([]byte(data + "extra = true\n")); err == nil {
		t.Fatal("decodeRegistry accepted an unknown registration field")
	}
	duplicate := data + strings.Replace(strings.Replace(data, "version = 1\n", "", 1), "backend", "other", 2)
	if _, err := decodeRegistry([]byte(duplicate)); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("expected an IPv4 collision, got %v", err)
	}
}
