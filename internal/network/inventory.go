package network

import "net/netip"

// Inventory is a versioned list of resources managed by Appnet on this host.
type Inventory[T any] struct {
	Version  int           `json:"version"`
	Complete bool          `json:"complete"`
	Items    []T           `json:"items"`
	Issues   []StatusIssue `json:"issues"`
}

// ServiceListEntry describes an Appnet registration and its observed workload and network.
type ServiceListEntry struct {
	Service         string     `json:"service"`
	Project         string     `json:"project"`
	Kind            string     `json:"kind"`
	Name            string     `json:"name"`
	Bridge          string     `json:"bridge,omitempty"`
	State           string     `json:"state"`
	AttachmentState string     `json:"attachment_state"`
	IPv4            netip.Addr `json:"ipv4,omitzero"`
	RegisteredIPv4  netip.Addr `json:"registered_ipv4"`
	Domain          string     `json:"domain,omitempty"`
	DomainState     string     `json:"domain_state"`
}

// BridgeListEntry describes a configured bridge and the service domains assigned to it.
type BridgeListEntry struct {
	Name    string       `json:"name"`
	Default bool         `json:"default"`
	Subnet  netip.Prefix `json:"subnet"`
	Gateway netip.Addr   `json:"gateway"`
	IPv4    []netip.Addr `json:"ipv4"`
	State   string       `json:"state"`
	Domains []string     `json:"domains"`
}

// ProjectListEntry groups service registrations by their project name.
type ProjectListEntry struct {
	Name     string   `json:"name"`
	Services []string `json:"services"`
}

// ContainerListEntry reports an independent container or a business member of a registered pod.
type ContainerListEntry struct {
	Name        string     `json:"name"`
	ID          string     `json:"id,omitempty"`
	State       string     `json:"state"`
	Service     string     `json:"service"`
	Project     string     `json:"project"`
	Pod         string     `json:"pod,omitempty"`
	Bridge      string     `json:"bridge,omitempty"`
	IPv4        netip.Addr `json:"ipv4,omitzero"`
	Domain      string     `json:"domain,omitempty"`
	DomainState string     `json:"domain_state,omitempty"`
}

// DNSListEntry compares Appnet's service name and address with the managed hosts records.
type DNSListEntry struct {
	Service        string       `json:"service"`
	Bridge         string       `json:"bridge,omitempty"`
	Domain         string       `json:"domain"`
	RegisteredIPv4 netip.Addr   `json:"registered_ipv4,omitzero"`
	HostsIPv4      []netip.Addr `json:"hosts_ipv4"`
	State          string       `json:"state"`
}

// DNSInventory includes host-wide gateway listeners alongside caller-visible records.
type DNSInventory struct {
	Inventory[DNSListEntry]
	Listeners []DNSListener `json:"listeners"`
}

// DNSListener is an endpoint declared in Appnet's systemd-resolved drop-in.
type DNSListener struct {
	Unit   string     `json:"unit"`
	Bridge string     `json:"bridge,omitempty"`
	IPv4   netip.Addr `json:"ipv4"`
	Port   uint16     `json:"port"`
	TCP    *bool      `json:"tcp"`
	UDP    *bool      `json:"udp"`
	State  string     `json:"state"`
}

// VethListEntry reports an Appnet attachment record and its observed state.
type VethListEntry struct {
	Service            string     `json:"service"`
	Project            string     `json:"project"`
	Bridge             string     `json:"bridge"`
	HostInterface      string     `json:"host_interface"`
	ContainerInterface string     `json:"container_interface"`
	RegisteredIPv4     netip.Addr `json:"registered_ipv4"`
	IPv4               netip.Addr `json:"ipv4,omitzero"`
	State              string     `json:"state"`
}

func inventoryFailure[T any](component string, err error) (Inventory[T], error) {
	return Inventory[T]{Version: 1, Issues: []StatusIssue{{Component: component}}}, err
}
