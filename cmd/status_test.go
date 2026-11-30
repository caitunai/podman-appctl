package cmd

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/caitunai/appnet/internal/network"
)

func TestStatusWritesPartialJSONAndDiagnosticsSeparately(t *testing.T) {
	var stdout, stderr bytes.Buffer
	queryErr := errors.New("status query failed")
	command := newStatusCommand(func(_ context.Context, log io.Writer, filter network.StatusFilter) (network.StatusReport, error) {
		if filter.Project != "demo" || filter.Service != "" {
			t.Fatalf("unexpected filter: %+v", filter)
		}
		if _, err := io.WriteString(log, "probe diagnostic\n"); err != nil {
			t.Fatal(err)
		}
		return network.StatusReport{Version: 1, Issues: []network.StatusIssue{{Component: "podman", Resource: "web"}}}, queryErr
	})
	command.SetArgs([]string{"--project", "demo"})
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	if err := command.Execute(); !errors.Is(err, queryErr) {
		t.Fatalf("Execute() returned %v, want %v", err, queryErr)
	}
	if !strings.Contains(stderr.String(), "probe diagnostic\n") || strings.Count(stdout.String(), "\n") != 1 {
		t.Fatalf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}
	var report network.StatusReport
	if err := json.Unmarshal(stdout.Bytes(), &report); err != nil || report.Version != 1 || report.Complete || len(report.Issues) != 1 {
		t.Fatalf("stdout report = %+v, %v", report, err)
	}
}

func TestNATListWritesOnlyJSONToStdout(t *testing.T) {
	var stdout, stderr bytes.Buffer
	command := newListCommand("list", "List DNAT mappings", func(_ context.Context, log io.Writer) (network.NATList[network.DNATEntry], error) {
		if _, err := io.WriteString(log, "nft query\n"); err != nil {
			t.Fatal(err)
		}
		return network.NATList[network.DNATEntry]{
			Version: 1, Complete: true, State: "ready",
			Items: []network.DNATEntry{{Service: "web", Protocol: "tcp", HostPort: 18000, ContainerPort: 8000, State: "installed"}},
		}, nil
	})
	command.SetArgs([]string{})
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	var result network.NATList[network.DNATEntry]
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || result.Version != 1 || !result.Complete || len(result.Items) != 1 || result.Items[0].HostPort != 18000 {
		t.Fatalf("stdout result = %+v, %v", result, err)
	}
	if stderr.String() != "nft query\n" || strings.Count(stdout.String(), "\n") != 1 || strings.Contains(stdout.String(), "target_listener") {
		t.Fatalf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}
}
