package network

import "net/netip"

// StatusFilter selects the Appnet services included in the report.
type StatusFilter struct {
	Service string
	Project string
}

// StatusReport is the versioned, machine-readable result of a status query.
type StatusReport struct {
	Version  int             `json:"version"`
	Complete bool            `json:"complete"`
	Host     StatusHost      `json:"host"`
	Bridges  []StatusBridge  `json:"bridges"`
	Services []StatusService `json:"services"`
	DNAT     []StatusDNAT    `json:"dnat"`
	Issues   []StatusIssue   `json:"issues"`
}

type StatusHost struct {
	IPv4Forwarding *bool         `json:"ipv4_forwarding"`
	SNAT           string        `json:"snat"`
	DNAT           string        `json:"dnat"`
	Isolation      string        `json:"isolation"`
	Listeners      StatusSockets `json:"listeners"`
}

type StatusBridge struct {
	Name         string       `json:"name"`
	Default      bool         `json:"default"`
	Subnet       netip.Prefix `json:"subnet"`
	Gateway      netip.Addr   `json:"gateway"`
	LANInterface string       `json:"lan_interface"`
	LANAddress   netip.Addr   `json:"lan_address"`
	State        string       `json:"state"`
	IPv4         []netip.Addr `json:"ipv4"`
	Ports        []string     `json:"ports"`
	SNAT         string       `json:"snat"`
	DNS          StatusDNS    `json:"dns"`
}

type StatusDNS struct {
	State          string `json:"state"`
	TCP            *bool  `json:"tcp"`
	UDP            *bool  `json:"udp"`
	ResolverFile   string `json:"resolver_file"`
	ResolverExists *bool  `json:"resolver_exists"`
}

type StatusService struct {
	Service      string           `json:"service"`
	Project      string           `json:"project"`
	OwnerUID     uint32           `json:"owner_uid"`
	Bridge       string           `json:"bridge,omitempty"`
	ExpectedIPv4 netip.Addr       `json:"expected_ipv4"`
	Workload     StatusWorkload   `json:"workload"`
	Attachment   StatusAttachment `json:"attachment"`
	Hosts        StatusHosts      `json:"hosts"`
	Listeners    StatusSockets    `json:"listeners"`
}

type StatusWorkload struct {
	Kind    string         `json:"kind"`
	Name    string         `json:"name"`
	ID      string         `json:"id,omitempty"`
	State   string         `json:"state"`
	InfraID string         `json:"infra_id,omitempty"`
	Members []StatusMember `json:"members,omitempty"`
}

type StatusMember struct {
	ID    string `json:"id"`
	State string `json:"state"`
}

type StatusAttachment struct {
	State              string       `json:"state"`
	HostInterface      string       `json:"host_interface,omitempty"`
	ContainerInterface string       `json:"container_interface,omitempty"`
	IPv4               []netip.Addr `json:"ipv4"`
}

type StatusHosts struct {
	Name  string       `json:"name,omitempty"`
	State string       `json:"state"`
	IPv4  []netip.Addr `json:"ipv4"`
}

type StatusSockets struct {
	State string         `json:"state"`
	Items []StatusSocket `json:"items"`
}

type StatusSocket struct {
	Protocol string `json:"protocol"`
	Address  string `json:"address"`
	Port     uint16 `json:"port"`
}

type StatusDNAT struct {
	Service           string     `json:"service"`
	Protocol          string     `json:"protocol"`
	HostPort          uint16     `json:"host_port"`
	ContainerPort     uint16     `json:"container_port"`
	TargetIPv4        netip.Addr `json:"target_ipv4,omitzero"`
	ExcludeInterfaces []string   `json:"exclude_interfaces"`
	State             string     `json:"state"`
	RouteLocalnet     *bool      `json:"route_localnet"`
	TargetListener    string     `json:"target_listener"`
}

type StatusIssue struct {
	Component string `json:"component"`
	Resource  string `json:"resource,omitempty"`
}

func newStatusReport() StatusReport {
	return StatusReport{
		Version: 1, Complete: true,
		Host:    StatusHost{SNAT: "unknown", DNAT: "unknown", Isolation: "unknown", Listeners: newStatusSockets("unknown")},
		Bridges: []StatusBridge{}, Services: []StatusService{}, DNAT: []StatusDNAT{}, Issues: []StatusIssue{},
	}
}

func newStatusSockets(state string) StatusSockets {
	return StatusSockets{State: state, Items: []StatusSocket{}}
}
