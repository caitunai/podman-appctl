package network

import (
	"slices"
	"testing"

	"github.com/caitunai/appnet/internal/config"
)

func TestBridgeRemovalSelectsOnlyItsServices(t *testing.T) {
	primary := config.HostNetwork{Bridge: "br-app", Primary: true}
	backend := config.HostNetwork{Bridge: "br-backend"}
	networks := config.HostNetworks{primary, backend}
	store := serviceStore{
		entries: map[string]Registration{
			"web": {}, "worker": {BridgeName: backend.Bridge},
		},
		attachments: map[string]attachment{
			"unregistered": {Bridge: backend.Bridge},
		},
	}
	for _, test := range []struct {
		target config.HostNetwork
		want   []string
	}{
		{primary, []string{"web"}},
		{backend, []string{"unregistered", "worker"}},
	} {
		services, err := store.bridgeServices(test.target, networks)
		if err != nil || !slices.Equal(services, test.want) {
			t.Errorf("bridgeServices(%q) = %v, %v, want %v", test.target.Bridge, services, err, test.want)
		}
	}
	store.attachments["web"] = attachment{Bridge: backend.Bridge}
	if _, err := store.bridgeServices(backend, networks); err == nil {
		t.Fatal("bridgeServices accepted an attachment on a different bridge than its registration")
	}
}

func TestBridgeRemovalRejectsServicesOwnedByOtherUsers(t *testing.T) {
	const owner = 1000
	target := config.HostNetwork{Bridge: "br-backend", OwnerUID: owner}
	networks := config.HostNetworks{target}
	store := serviceStore{
		entries: map[string]Registration{
			"own": {BridgeName: target.Bridge, OwnerUID: owner},
		},
		attachments: map[string]attachment{
			"foreign": {Bridge: target.Bridge, Registration: Registration{OwnerUID: 1001}},
		},
	}
	if _, err := store.bridgeRemovalServices(owner, target, networks); err == nil {
		t.Fatal("bridge removal accepted another user's runtime attachment")
	}
	if services, err := store.bridgeRemovalServices(0, target, networks); err != nil || !slices.Equal(services, []string{"foreign", "own"}) {
		t.Fatalf("administrator bridge removal = %v, %v", services, err)
	}
	delete(store.attachments, "foreign")
	store.entries["foreign"] = Registration{BridgeName: target.Bridge, OwnerUID: 1001}
	if _, err := store.bridgeRemovalServices(owner, target, networks); err == nil {
		t.Fatal("bridge removal accepted another user's inactive registration")
	}
	delete(store.entries, "foreign")
	if services, err := store.bridgeRemovalServices(owner, target, networks); err != nil || !slices.Equal(services, []string{"own"}) {
		t.Fatalf("owner bridge removal = %v, %v", services, err)
	}
}
