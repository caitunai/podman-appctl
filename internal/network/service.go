package network

import "net/netip"

// Registration is the persistent identity and address of a service.
type Registration struct {
	Project       string     `json:"project"`
	OwnerUID      uint32     `json:"owner_uid"`
	ContainerName string     `json:"container_name,omitempty"`
	PodName       string     `json:"pod_name,omitempty"`
	BridgeName    string     `json:"bridge_name,omitempty"`
	IPv4          netip.Addr `json:"ipv4"`
}

// ServiceNetwork is the JSON result of a completed service operation.
type ServiceNetwork struct {
	Version int    `json:"version"`
	Service string `json:"service"`
	Registration
	ContainerID         string `json:"container_id,omitempty"`
	PodID               string `json:"pod_id,omitempty"`
	InfraContainerID    string `json:"infra_container_id,omitempty"`
	Bridge              string `json:"bridge,omitempty"`
	CIDR                string `json:"cidr,omitempty"`
	Gateway             string `json:"gateway,omitempty"`
	HostInterface       string `json:"host_interface,omitempty"`
	ContainerInterface  string `json:"container_interface,omitempty"`
	Attached            bool   `json:"attached"`
	RegistrationRemoved bool   `json:"registration_removed"`
}
