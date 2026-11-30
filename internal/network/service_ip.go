package network

import "net/netip"

// ServiceIP is the verified Appnet IPv4 address of a registered container or Pod.
type ServiceIP struct {
	Version int               `json:"version"`
	Service string            `json:"service"`
	Kind    string            `json:"kind"`
	Name    string            `json:"name"`
	ID      string            `json:"id"`
	Bridge  string            `json:"bridge"`
	IPv4    netip.Addr        `json:"ipv4"`
	Members []ServiceIPMember `json:"members"`
}

// ServiceIPMember is a running business container using the Pod's Appnet network.
type ServiceIPMember struct {
	Name string     `json:"name"`
	ID   string     `json:"id"`
	IPv4 netip.Addr `json:"ipv4"`
}
