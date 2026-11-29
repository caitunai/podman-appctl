package network

import "testing"

func TestPodmanAttachRequiresInitializedContainer(t *testing.T) {
	for _, test := range []struct {
		name      string
		container inspectedContainer
		want      bool
	}{
		{"initialized with isolated network", inspectedContainer{State: "initialized", Mode: "none", PID: 32726}, true},
		{"created before init", inspectedContainer{State: "created", Mode: "none", PID: 0}, false},
		{"created is distinct from initialized", inspectedContainer{State: "created", Mode: "none", PID: 32726}, false},
		{"initialized without PID", inspectedContainer{State: "initialized", Mode: "none", PID: 0}, false},
		{"initialized with Podman networking", inspectedContainer{State: "initialized", Mode: "pasta", PID: 32726}, false},
		{"running", inspectedContainer{State: "running", Mode: "none", PID: 32726}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := test.container.readyForAttach(); got != test.want {
				t.Fatalf("readyForAttach() = %t, want %t", got, test.want)
			}
		})
	}
}
