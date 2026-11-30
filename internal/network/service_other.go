//go:build !linux

package network

import (
	"context"
	"errors"
	"io"
	"net/netip"

	"github.com/caitunai/appnet/internal/config"
)

// CreatePod creates and attaches an initialized rootless Pod.
func CreatePod(context.Context, io.Writer, string, string, string, uint32, netip.Addr) (ServiceNetwork, error) {
	return ServiceNetwork{}, errors.New("creating Appnet pods requires Linux")
}

// RemovePod removes a registered Pod with no active business containers.
func RemovePod(context.Context, io.Writer, string) error {
	return errors.New("removing Appnet pods requires Linux")
}

// Attach connects a registered service to the host bridge.
func Attach(context.Context, io.Writer, string, string, *Registration) (ServiceNetwork, error) {
	return ServiceNetwork{}, errors.New("attaching a service requires Linux")
}

// Detach disconnects a stopped service from the host bridge.
func Detach(context.Context, io.Writer, string, string, bool) (ServiceNetwork, error) {
	return ServiceNetwork{}, errors.New("detaching a service requires Linux")
}

// Initialize prepares Appnet networking and the applicable DNS listeners.
func Initialize(context.Context, io.Writer, string) error {
	return errors.New("initializing the host network requires Linux")
}

// AddDNAT saves and applies an IPv4 port mapping to a registered service.
func AddDNAT(context.Context, io.Writer, DNATForward) error {
	return errors.New("configuring DNAT requires Linux")
}

// RemoveDNAT withdraws an IPv4 host port mapping.
func RemoveDNAT(context.Context, io.Writer, string, uint16) error {
	return errors.New("removing DNAT requires Linux")
}

// ApplyDNATBatch applies an authorized batch of IPv4 port mapping changes.
func ApplyDNATBatch(context.Context, io.Writer, DNATBatch) (DNATBatchResult, error) {
	return DNATBatchResult{}, errors.New("updating DNAT requires Linux")
}

// RemoveService removes a registered Podman target and its Appnet resources.
func RemoveService(context.Context, io.Writer, string) error {
	return errors.New("removing Appnet services requires Linux")
}

// RemoveBridge removes a configured bridge and the services that use it.
func RemoveBridge(context.Context, io.Writer, string) (config.Result, error) {
	return config.Result{}, errors.New("removing Appnet bridges requires Linux")
}

// ReadStatus reports live Appnet status without changing its configuration.
func ReadStatus(context.Context, io.Writer, StatusFilter) (StatusReport, error) {
	report := newStatusReport()
	report.Complete = false
	report.Issues = append(report.Issues, StatusIssue{Component: "platform"})
	return report, errors.New("reading Appnet status requires Linux")
}

// ReadServiceIP reports the live Appnet address of one authorized service.
func ReadServiceIP(context.Context, io.Writer, string, string) (ServiceIP, error) {
	return ServiceIP{}, errors.New("reading Appnet addresses requires Linux")
}

// ListSNAT reports configured outbound rules and their installation state.
func ListSNAT(context.Context, io.Writer) (NATList[SNATEntry], error) {
	return natListFailure[SNATEntry]("platform", errors.New("listing SNAT rules requires Linux"))
}

// ListDNAT reports registered port mappings and their installation state.
func ListDNAT(context.Context, io.Writer) (NATList[DNATEntry], error) {
	return natListFailure[DNATEntry]("platform", errors.New("listing DNAT mappings requires Linux"))
}
