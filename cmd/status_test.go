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
