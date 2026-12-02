package cmd

import (
	"bytes"
	"context"
	"errors"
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

func TestDNATApplyFailureReceipt(t *testing.T) {
	failure := errors.New("batch failed")
	for _, rejected := range []bool{true, false} {
		var stdout bytes.Buffer
		command := newDNATApplyCommand(func(context.Context, io.Writer, network.DNATBatch) (network.DNATBatchResult, error) {
			return network.DNATBatchResult{Version: 1, Rejected: rejected}, failure
		})
		command.SetOut(&stdout)
		command.SetErr(io.Discard)
		command.SetArgs([]string{"--add", "web:tcp:18080:80"})
		if err := command.ExecuteContext(t.Context()); !errors.Is(err, failure) {
			t.Fatalf("rejected=%t: expected batch error, got %v", rejected, err)
		}
		want := ""
		if rejected {
			want = "{\"version\":1,\"added\":0,\"updated\":0,\"removed\":0,\"rejected\":true}\n"
		}
		if stdout.String() != want {
			t.Fatalf("rejected=%t: stdout = %q, want %q", rejected, stdout.String(), want)
		}
	}
}
