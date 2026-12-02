package network

import (
	"errors"
	"fmt"
	"strconv"
)

// DNATForward publishes a host port to a registered service on eligible interfaces.
type DNATForward struct {
	Protocol          string
	HostPort          uint16
	Service           string
	ContainerPort     uint16
	ExcludeInterfaces []string
}

// DNATBatch adds mappings and withdraws mappings that match the supplied old values.
// A port in both lists is replaced with the new value.
type DNATBatch struct {
	Add    []DNATForward
	Remove []DNATForward
}

// DNATBatchResult counts changes to the persistent registry.
type DNATBatchResult struct {
	Version int `json:"version"`
	Added   int `json:"added"`
	Updated int `json:"updated"`
	Removed int `json:"removed"`
	// Rejected confirms validation failed before staging or applying changes,
	// with no pending host transaction to recover.
	Rejected bool `json:"rejected,omitzero"`
}

type forwardPort struct {
	protocol string
	port     uint16
}

func (port forwardPort) String() string {
	return port.protocol + ":" + strconv.FormatUint(uint64(port.port), 10)
}

func (port forwardPort) validate() error {
	if port.protocol != "tcp" && port.protocol != "udp" {
		return fmt.Errorf("unsupported DNAT protocol %q: use tcp or udp", port.protocol)
	}
	if port.port == 0 {
		return errors.New("host port must be between 1 and 65535")
	}
	return nil
}

func (forward DNATForward) key() forwardPort {
	return forwardPort{protocol: forward.Protocol, port: forward.HostPort}
}
