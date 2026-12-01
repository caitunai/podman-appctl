package identity

import (
	"os"
	"strings"
	"testing"
)

func TestRequireAdministratorExplainsDelegatedSudo(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("requires a root process to simulate sudo")
	}
	t.Setenv("SUDO_UID", "1000")
	err := RequireAdministrator("initializing the host network")
	if err == nil || !strings.Contains(err.Error(), "sudo env -u SUDO_UID /usr/local/bin/appnet") {
		t.Fatalf("expected administrator invocation in permission error, got %v", err)
	}
}

func TestPrivilegedUIDDistinguishesAdministratorAndSudoCaller(t *testing.T) {
	for _, tc := range []struct {
		name      string
		real      int
		effective int
		sudoUID   string
		present   bool
		want      uint32
		wantError bool
	}{
		{name: "administrator"},
		{name: "sudo from root", sudoUID: "0", present: true},
		{name: "delegated sudo", sudoUID: "1000", present: true, want: 1000},
		{name: "retained real UID", real: 1000, sudoUID: "0", present: true, want: 1000},
		{name: "unprivileged invocation", real: 1000, effective: 1000, sudoUID: "0", present: true, wantError: true},
		{name: "empty sudo UID", present: true, wantError: true},
		{name: "invalid sudo UID", sudoUID: "4294967295", present: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			uid, err := privilegedUID(tc.real, tc.effective, tc.sudoUID, tc.present)
			if uid != tc.want || (err != nil) != tc.wantError {
				t.Fatalf("privilegedUID() = %d, %v, want %d (error %t)", uid, err, tc.want, tc.wantError)
			}
		})
	}
}
