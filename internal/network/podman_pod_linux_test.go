package network

import (
	"encoding/json/v2"
	"net/netip"
	"strings"
	"testing"

	"github.com/caitunai/appnet/internal/config"
)

const (
	testPodID   = "8fd501acd6376c04a84ffe72b7de68f9c31666b8cb1a22430538c5a8ed0dab96"
	testInfraID = "4ddf3bb022294a1cc868cea72deffcde92a0bdb6134f12f5e69a3b00cc65f351"
	testMember  = "752de6af18da87aa71b0bd548479f06cb7dba2adbc4fbdbd499cb424aefa1fc2"
)

func TestInspectPodAndInfra(t *testing.T) {
	const name = "appnet-pod-probe"
	const running = testPodID + " " + name + " " + testInfraID + " Running ipc net uts\n" +
		testInfraID + " probe-infra initialized\n" + testMember + " probe-web running\n"
	pod, err := parseInspectedPod([]byte(running), name)
	if err != nil || pod.State != "running" || !pod.SharesNet || pod.InfraID != testInfraID || len(pod.Members) != 2 {
		t.Fatalf("pod inspection = %+v, %v", pod, err)
	}
	if err := pod.requireInactiveMembers(); err == nil || !strings.Contains(err.Error(), "running") {
		t.Fatalf("running pod member was accepted: %v", err)
	}
	pod.Members[1].State = "configured"
	if err := pod.requireInactiveMembers(); err != nil {
		t.Fatal(err)
	}
	const infraData = testInfraID + " probe-infra initialized none 36438 " + testPodID + " true\n"
	infra, err := parseInspectedContainer([]byte(infraData), testInfraID)
	if err != nil || !infra.Infra || infra.PodID != pod.ID || !infra.readyForAttach() {
		t.Fatalf("infra inspection = %+v, %v", infra, err)
	}
	if _, err := parseInspectedPod([]byte(running), "different-pod"); err == nil {
		t.Fatal("accepted an unrelated pod identity")
	}
}

func TestPodRemovalReportsAllActiveBusinessContainers(t *testing.T) {
	pod := inspectedPod{
		Name:    "probe",
		InfraID: testInfraID,
		Members: []podMember{
			{ID: testInfraID, Name: "probe-infra", State: "running"},
			{ID: "worker-id", Name: "probe-worker", State: "paused"},
			{ID: "web-id", Name: "probe-web", State: "running"},
			{ID: "job-id", Name: "probe-job", State: "exited"},
		},
	}
	const want = `stop or finish these containers before removing pod "probe": probe-web (web-id, running); probe-worker (worker-id, paused)`
	if err := pod.requireRemovableMembers(); err == nil || err.Error() != want {
		t.Fatalf("requireRemovableMembers() = %v, want %q", err, want)
	}
	pod.Members[1].State = "stopped"
	pod.Members[2].State = "initialized"
	if err := pod.requireRemovableMembers(); err != nil {
		t.Fatalf("inactive business containers or a running infra blocked removal: %v", err)
	}
}

func TestAuthorizePodCreation(t *testing.T) {
	for _, tc := range []struct {
		name          string
		caller, owner uint32
		allowed       bool
	}{
		{name: "administrator on a shared bridge", allowed: true},
		{name: "administrator on an owned bridge", owner: 1000, allowed: true},
		{name: "owner", caller: 1000, owner: 1000, allowed: true},
		{name: "deployment user on a shared bridge", caller: 1000},
		{name: "different deployment user", caller: 1001, owner: 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := authorizePodCreation(tc.caller, config.HostNetwork{Bridge: "br-app", OwnerUID: tc.owner})
			if (err == nil) != tc.allowed {
				t.Fatalf("authorizePodCreation() = %v, want allowed = %t", err, tc.allowed)
			}
		})
	}
}

func TestPodAttachmentRecordsInfraAndPodIdentity(t *testing.T) {
	ip := netip.MustParseAddr("10.201.55.21")
	entry := Registration{Project: "example", OwnerUID: 1000, PodName: "web", IPv4: ip}
	current := attachment{
		Registration: entry, ContainerID: testInfraID, PodID: testPodID, NetNS: namespaceID{Inode: 10},
		Bridge: "br-app", CIDR: netip.PrefixFrom(ip, 24), Gateway: netip.MustParseAddr("10.201.55.1"), HostInterface: "apabcde234567f",
	}
	data, err := json.Marshal(map[string]attachment{"web": current})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := decodeAttachments(data)
	if err != nil || loaded["web"].PodID != testPodID || loaded["web"].ContainerID != testInfraID {
		t.Fatalf("decodeAttachments() = %+v, %v", loaded, err)
	}
	result := serviceNetwork("web", entry, current)
	if result.PodID != testPodID || result.InfraContainerID != testInfraID || result.ContainerID != "" {
		t.Fatalf("unexpected pod network result %+v", result)
	}
	current.PodID = ""
	data, err = json.Marshal(map[string]attachment{"web": current})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodeAttachments(data); err == nil {
		t.Fatal("accepted a pod attachment without its pod ID")
	}
}
