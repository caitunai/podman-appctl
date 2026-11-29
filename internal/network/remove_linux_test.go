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
