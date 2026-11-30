package cmd

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/netip"
	"strings"
	"testing"

	"github.com/caitunai/appnet/internal/network"
)

func TestIPCommandWritesMemberAddressAndKeepsLogsSeparate(t *testing.T) {
	var stdout, stderr bytes.Buffer
	addr := netip.MustParseAddr("10.201.55.30")
	command := newIPCommand(func(_ context.Context, log io.Writer, service, member string) (network.ServiceIP, error) {
		if service != "demo" || member != "web" {
			t.Fatalf("unexpected selector %q / %q", service, member)
		}
		if _, err := io.WriteString(log, "network query\n"); err != nil {
			t.Fatal(err)
		}
		return network.ServiceIP{
			Version: 1, Service: service, Kind: "pod", Name: "demo-pod", IPv4: addr,
			Members: []network.ServiceIPMember{{Name: member, ID: "web-id", IPv4: addr}},
		}, nil
	})
	command.SetArgs([]string{"demo", "--member", "web"})
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	var result network.ServiceIP
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil || result.Version != 1 || result.IPv4 != addr ||
		len(result.Members) != 1 || result.Members[0].Name != "web" || result.Members[0].IPv4 != addr {
		t.Fatalf("unexpected IP result: %s, %v", stdout.Bytes(), err)
	}
	if strings.Count(stdout.String(), "\n") != 1 || stderr.String() != "network query\n" {
		t.Fatalf("stdout = %q, stderr = %q", stdout.String(), stderr.String())
	}
}

func TestIPCommandWritesNoAddressOnFailedQuery(t *testing.T) {
	var stdout bytes.Buffer
	queryErr := errors.New("stale attachment")
	command := newIPCommand(func(context.Context, io.Writer, string, string) (network.ServiceIP, error) {
		return network.ServiceIP{IPv4: netip.MustParseAddr("10.201.55.30")}, queryErr
	})
	command.SetArgs([]string{"demo"})
	command.SetOut(&stdout)
	command.SetErr(io.Discard)
	if err := command.Execute(); !errors.Is(err, queryErr) || stdout.Len() != 0 {
		t.Fatalf("Execute() = %v, stdout = %q", err, stdout.String())
	}
}
