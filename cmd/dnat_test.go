package cmd

import (
	"bytes"
	"context"
	"io"
	"reflect"
	"testing"

	"github.com/caitunai/appnet/internal/network"
)

func TestDNATApplyCommand(t *testing.T) {
	want := network.DNATBatch{
		Add: []network.DNATForward{
			{Service: "web", Protocol: "tcp", HostPort: 18080, ContainerPort: 8080, ExcludeInterfaces: []string{"eth1", "eth2"}},
			{Service: "dns", Protocol: "udp", HostPort: 15353, ContainerPort: 53},
		},
		Remove: []network.DNATForward{{Service: "web", Protocol: "tcp", HostPort: 18080, ContainerPort: 80}},
	}
	var stdout, stderr bytes.Buffer
	command := newDNATApplyCommand(func(_ context.Context, log io.Writer, batch network.DNATBatch) (network.DNATBatchResult, error) {
		if log != &stderr || !reflect.DeepEqual(batch, want) {
			t.Fatalf("unexpected batch or diagnostic stream: %+v", batch)
		}
		return network.DNATBatchResult{Version: 1, Added: 1, Updated: 1}, nil
	})
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs([]string{
		"--remove", "web:tcp:18080:80",
		"--add", "web:tcp:18080:8080:eth1:eth2",
		"--add", "dns:udp:15353:53",
	})
	if err := command.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := "{\"version\":1,\"added\":1,\"updated\":1,\"removed\":0}\n"; stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", stdout.String(), want)
	}
}
