package model

// Hop states.
const (
	HopOK         = "ok"
	HopBroken     = "broken"
	HopWarning    = "warning"
	HopNotChecked = "not-checked"
	HopNone       = "none"
)

// Hop is one step on a VM's path in or out of the VPC.
type Hop struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	State  string `json:"state"` // ok|broken|warning|not-checked|none
	Reason string `json:"reason"`
	Link   string `json:"link"`
}

// InboundEntry is one way in from outside, such as a port that is admitted.
type InboundEntry struct {
	Via      string `json:"via"`
	Protocol string `json:"protocol"`
	Port     string `json:"port"`
	State    string `json:"state"`
	Reason   string `json:"reason"`
}

// InterfacePath is the outbound and inbound path of one VM interface.
type InterfacePath struct {
	Interface      string         `json:"interface"`
	NetworkKey     string         `json:"networkKey"`
	NetworkName    string         `json:"networkName"`
	NetworkKind    string         `json:"networkKind"`
	Management     string         `json:"management"`
	Outbound       []Hop          `json:"outbound"`
	Inbound        []Hop          `json:"inbound"`
	InboundEntries []InboundEntry `json:"inboundEntries"`
	// LoadBalancers has one hop per load balancer listener that can send to
	// this interface. A member failing its health check is broken.
	LoadBalancers []Hop  `json:"loadBalancers"`
	State         string `json:"state"`
}

// VMPath is the full path report for one VM.
type VMPath struct {
	Namespace  string          `json:"namespace"`
	Name       string          `json:"name"`
	State      string          `json:"state"`
	Summary    string          `json:"summary"`
	Interfaces []InterfacePath `json:"interfaces"`
	VPCError   string          `json:"vpcError,omitempty"`
	// VPCPending: the server has no VPC data yet; the VPC hops are
	// not-checked and the client should ask again shortly.
	VPCPending bool `json:"vpcPending,omitempty"`
	// VPCFetchedAt is when the VPC data used was fetched (RFC3339); it can
	// be older than the 25 s refresh when a fetch failed.
	VPCFetchedAt string `json:"vpcFetchedAt,omitempty"`
}

// TopologyMap is the whole-cluster view: every network, VM and gateway, plus
// the VPC subnets and the internet-facing addresses.
type TopologyMap struct {
	Networks []MapNetwork `json:"networks"`
	VMs      []MapVM      `json:"vms"`
	Gateways []MapGateway `json:"gateways"`
	// LoadBalancers are the VPCLoadBalancers and the VMs they send to.
	LoadBalancers []MapLoadBalancer `json:"loadBalancers"`
	Subnets       []MapSubnet       `json:"subnets"`
	Internet      MapInternet       `json:"internet"`
	VPCError      string            `json:"vpcError,omitempty"`
	// VPCPending, VPCFetchedAt: as on VMPath.
	VPCPending   bool   `json:"vpcPending,omitempty"`
	VPCFetchedAt string `json:"vpcFetchedAt,omitempty"`
}

// MapNetwork is one CUDN or UDN. State is ok|broken|not-checked|none; a
// network this tool does not manage is none, never broken.
type MapNetwork struct {
	Key        string `json:"key"`
	Name       string `json:"name"`
	Namespace  string `json:"namespace"`
	Kind       string `json:"kind"`
	Topology   string `json:"topology"`
	Management string `json:"management"`
	State      string `json:"state"`
	SubnetID   string `json:"subnetId"`
	CIDR       string `json:"cidr"`
	VLAN       string `json:"vlan"`
	SubnetName string `json:"subnetName"`
	// SubnetSource says where SubnetName came from: managed,
	// seen-through-vms, several, not-found, no-vms, or "" (not a LocalNet,
	// or no VPC data).
	SubnetSource string `json:"subnetSource"`
	// GatewayName is the gateway serving a Layer2 network ("" for none).
	GatewayName string `json:"gatewayName"`
	// Services says whether the serving gateway hands out DHCP and DNS on this
	// network. Nil when no gateway serves the network.
	Services *MapNetworkServices `json:"services,omitempty"`
}

// MapNetworkServices is "on" or "off" for each service, as the gateway's spec
// and the network's own override set it.
type MapNetworkServices struct {
	DHCP string `json:"dhcp"`
	DNS  string `json:"dns"`
}

// MapVMInterface is one VM interface as the map shows it.
type MapVMInterface struct {
	Name       string `json:"name"`
	NetworkKey string `json:"networkKey"`
	IP         string `json:"ip"`
	MAC        string `json:"mac"`
}

// MapVMLine is one short line on a VM card: how the VM gets out, or how it
// is reached from outside. State is ok|broken|warning|not-checked|none.
type MapVMLine struct {
	State string `json:"state"`
	Text  string `json:"text"`
}

// MapVM is one VM. State is the VM path state; Out and In come from the same
// path.
type MapVM struct {
	Namespace  string           `json:"namespace"`
	Name       string           `json:"name"`
	State      string           `json:"state"`
	Running    bool             `json:"running"`
	Interfaces []MapVMInterface `json:"interfaces"`
	Out        MapVMLine        `json:"out"`
	In         MapVMLine        `json:"in"`
}

// MapGateway is one VPCNetworkGateway.
type MapGateway struct {
	Namespace        string   `json:"namespace"`
	Name             string   `json:"name"`
	State            string   `json:"state"`
	NetworkKeys      []string `json:"networkKeys"`
	UplinkNetworkKey string   `json:"uplinkNetworkKey"`
	FloatingIP       string   `json:"floatingIp"`
	PARCIDR          string   `json:"parCidr"`
	// HA is set when the gateway runs an active and a standby router pod.
	HA *MapGatewayHA `json:"ha,omitempty"`
	// SiteHold is Warm or PilotLight while a Standby site holds the gateway back.
	SiteHold string `json:"siteHold,omitempty"`
}

// MapGatewayHA is the member pair of a high availability gateway.
type MapGatewayHA struct {
	ActiveMember int32              `json:"activeMember"`
	StandbyReady bool               `json:"standbyReady"`
	Members      []MapGatewayMember `json:"members"`
}

// MapGatewayMember is one router pod of the pair. Role is Active, Standby or Down.
type MapGatewayMember struct {
	Index    int32  `json:"index"`
	NodeName string `json:"nodeName,omitempty"`
	Role     string `json:"role"`
	Ready    bool   `json:"ready"`
}

// MapLoadBalancer is one VPCLoadBalancer. State is the worse of its phase and
// its members' health. MemberVMs are "<namespace>/<name>".
type MapLoadBalancer struct {
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	Exposure  string `json:"exposure"`
	State     string `json:"state"`
	Address   string `json:"address"`
	// Gateway is the VPCNetworkGateway (same namespace) that runs a gateway
	// engine load balancer; "" for a VPC load balancer.
	Gateway   string   `json:"gateway"`
	MemberVMs []string `json:"memberVMs"`
}

// MapSubnet is one VPC subnet in the cluster's VPC.
type MapSubnet struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	CIDR              string `json:"cidr"`
	PublicGatewayName string `json:"publicGatewayName"`
	NetworkACLName    string `json:"networkAclName"`
}

// MapInternet lists the addresses that face the internet.
type MapInternet struct {
	FloatingIPs []string `json:"floatingIps"`
	PARs        []string `json:"pars"`
}
