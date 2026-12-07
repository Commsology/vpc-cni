package network

// NetworkInfo describes a Kubernetes network definition (CUDN or UDN).
type NetworkInfo struct {
	// Name of the network resource
	Name string
	// Namespace of the network resource (empty for cluster-scoped CUDNs)
	Namespace string
	// Topology is "LocalNet" or "Layer2"
	Topology string
	// Role is "Primary" or "Secondary"
	Role string
	// Kind is "ClusterUserDefinedNetwork" or "UserDefinedNetwork"
	Kind string
}

// IsLocalNet returns true if the network uses LocalNet topology (requires VPC resources).
func (n *NetworkInfo) IsLocalNet() bool {
	return n.Topology == "LocalNet"
}

// IsLayer2 returns true if the network uses Layer2 topology (overlay-only, no VPC resources).
func (n *NetworkInfo) IsLayer2() bool {
	return n.Topology == "Layer2"
}
