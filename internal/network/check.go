package network

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"

	"github.com/caitunai/appnet/internal/config"
)

// Check reports whether the configured host network is ready without changing it.
func Check(ctx context.Context, log io.Writer) error {
	if runtime.GOOS != "linux" {
		return errors.New("checking the host network requires Linux")
	}
	host, err := config.LoadHost()
	if err != nil {
		return err
	}
	return check(ctx, host, loggedCommands(log))
}

func check(ctx context.Context, host config.HostNetwork, run commandRunner) error {
	state, err := inspectHost(ctx, run)
	if err != nil {
		return err
	}
	readiness, err := state.assess(host)
	if err != nil {
		return err
	}
	var issues []error
	if readiness.bridgeExists {
		if !readiness.bridgeUp {
			issues = append(issues, fmt.Errorf("bridge %q is down", host.Bridge))
		}
		if !readiness.gatewaySet {
			issues = append(issues, fmt.Errorf("bridge %q is missing gateway %s", host.Bridge, host.Gateway))
		}
	} else {
		issues = append(issues, fmt.Errorf("bridge %q does not exist", host.Bridge))
	}
	if !readiness.forwarding {
		issues = append(issues, fmt.Errorf("%s is 0, expected 1", ipv4Forwarding))
	}
	if err := errors.Join(issues...); err != nil {
		return fmt.Errorf("host network is not ready: %w", err)
	}
	return nil
}
