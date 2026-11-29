//go:build !linux

package network

import (
	"context"
	"errors"
	"io"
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
