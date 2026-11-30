package network

import "net/netip"

// NATList is a versioned snapshot of Appnet NAT rules or mappings.
type NATList[T any] struct {
	Version  int           `json:"version"`
	Complete bool          `json:"complete"`
	State    string        `json:"state"`
	Items    []T           `json:"items"`
	Issues   []StatusIssue `json:"issues"`
}

// SNATEntry describes one bridge's configured outbound rule and its observed state.
type SNATEntry struct {
	Bridge       string       `json:"bridge"`
	Subnet       netip.Prefix `json:"subnet"`
	LANInterface string       `json:"lan_interface"`
	LANAddress   netip.Addr   `json:"lan_address"`
	State        string       `json:"state"`
}

// DNATEntry describes a registered port mapping and its observed rules.
type DNATEntry struct {
	Service           string     `json:"service"`
	Protocol          string     `json:"protocol"`
	HostPort          uint16     `json:"host_port"`
	ContainerPort     uint16     `json:"container_port"`
	TargetIPv4        netip.Addr `json:"target_ipv4,omitzero"`
	ExcludeInterfaces []string   `json:"exclude_interfaces"`
	State             string     `json:"state"`
	RouteLocalnet     *bool      `json:"route_localnet"`
}

func natListFailure[T any](component string, err error) (NATList[T], error) {
	return NATList[T]{Version: 1, State: "unknown", Items: []T{}, Issues: []StatusIssue{{Component: component}}}, err
}
