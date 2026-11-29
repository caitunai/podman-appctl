//go:build !linux

package network

import (
	"context"
	"errors"
	"io"

	"github.com/caitunai/appnet/internal/config"
)

// Attach connects a registered service to the host bridge.
func Attach(context.Context, io.Writer, string, *Registration) (ServiceNetwork, error) {
	return ServiceNetwork{}, errors.New("attaching a service requires Linux")
}

// Detach disconnects a stopped service from the host bridge.
func Detach(context.Context, io.Writer, string, bool) (ServiceNetwork, error) {
	return ServiceNetwork{}, errors.New("detaching a service requires Linux")
}

func pruneServiceHosts() error {
	return errors.New("managing service host records requires Linux")
}

// AddDNAT saves and applies an IPv4 port mapping to a registered service.
func AddDNAT(context.Context, io.Writer, DNATForward) error {
	return errors.New("configuring DNAT requires Linux")
}

// RemoveDNAT withdraws an IPv4 host port mapping.
func RemoveDNAT(context.Context, io.Writer, string, uint16) error {
	return errors.New("removing DNAT requires Linux")
}

func initializeDNAT(context.Context, config.HostNetwork, commandRunner) error {
	return errors.New("restoring DNAT requires Linux")
}
