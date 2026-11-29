package network

import (
	"strings"
	"testing"
)

func TestCheckOnlyQueriesHostNetwork(t *testing.T) {
	tests := []struct {
		name     string
		commands []expectedCommand
		want     []string
	}{
		{
			name:     "ready without attached ports",
			commands: expectInspection("["+lanLink+","+bridgeReady+"]", bridgeRoutes, "1"),
		},
		{
			name:     "missing bridge and disabled forwarding",
			commands: expectInspection("["+lanLink+"]", baseRoutes, "0"),
			want:     []string{`bridge "br-app" does not exist`, "net.ipv4.ip_forward is 0, expected 1"},
		},
		{
			name:     "down bridge without gateway",
			commands: expectInspection("["+lanLink+","+bridgeDown+"]", baseRoutes, "1"),
			want:     []string{`bridge "br-app" is down`, `bridge "br-app" is missing gateway 10.201.1.1/24`},
		},
		{
			name:     "configured LAN address is missing",
			commands: expectInspection("["+strings.Replace(lanLink, "172.17.37.116", "172.17.37.120", 1)+"]", baseRoutes, "1"),
			want:     []string{`LAN interface "ens18" must be up with IPv4 address 172.17.37.116`},
		},
		{
			name:     "valid bridge is missing its connected route",
			commands: expectInspection("["+lanLink+","+bridgeReady+"]", baseRoutes, "1"),
			want:     []string{`missing connected route for 10.201.1.0/24 on Appnet bridge "br-app"`},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := check(t.Context(), testHostNetwork(), expectCommands(t, test.commands))
			if len(test.want) == 0 {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			for _, message := range test.want {
				if err == nil || !strings.Contains(err.Error(), message) {
					t.Errorf("check returned %v, want %q", err, message)
				}
			}
		})
	}
}
