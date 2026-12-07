package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// VPCNetworkGatewaySpec defines the desired state of a VPCNetworkGateway.
// It merges the concepts of VPCGateway (VPC API resources) and VPCRouter
// (pod lifecycle) into a single resource.
type VPCNetworkGatewaySpec struct {
	// Uplink is the VPC-facing interface configuration.
	// When nil, the gateway operates as an internal-only router with no VPC uplink.
	// +optional
	Uplink *UplinkSpec `json:"uplink,omitempty"`

	// Networks are the LocalNet CUDNs/UDNs the router pod attaches to.
	// +kubebuilder:validation:MinItems=1
	Networks []NetworkAttachment `json:"networks"`

	// NAT defines SNAT/DNAT/NoNAT rules for the gateway.
	// +optional
	NAT *GatewayNAT `json:"nat,omitempty"`

	// DHCP controls DHCP server functionality on the gateway router pod.
	// +optional
	DHCP *RouterDHCP `json:"dhcp,omitempty"`

	// DNS configures the DNS forwarder on the gateway's segments.
	// +optional
	DNS *GatewayDNS `json:"dns,omitempty"`

	// Firewall defines firewall rules for the gateway.
	// +optional
	Firewall *GatewayFirewall `json:"firewall,omitempty"`

	// HighAvailability makes the gateway run an active and a standby router pod
	// on two different workers. The operator decides which one is active.
	// +optional
	HighAvailability *GatewayHA `json:"highAvailability,omitempty"`

	// Pod defines pod-level overrides for the router pod.
	// +optional
	Pod *RouterPodSpec `json:"pod,omitempty"`

	// Metrics configures the optional metrics exporter sidecar.
	// +optional
	Metrics *MetricsSpec `json:"metrics,omitempty"`
}

// MetricsSpec configures the optional Prometheus metrics exporter sidecar.
type MetricsSpec struct {
	// Enabled controls whether the metrics exporter sidecar is injected.
	Enabled bool `json:"enabled"`

	// Port is the TCP port the sidecar listens on.
	// Defaults to 9100 if not specified.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=65535
	// +optional
	Port int32 `json:"port,omitempty"`
}

// UplinkSpec defines the VPC-facing interface configuration for the gateway.
type UplinkSpec struct {
	// Network is the name of the LocalNet CUDN/UDN for the VPC-facing interface.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Network string `json:"network"`

	// Namespace is the namespace where the uplink network-attachment-definition exists.
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// SecurityGroupIDs is a list of VPC security group IDs for the uplink VNI.
	// +optional
	SecurityGroupIDs []string `json:"securityGroupIDs,omitempty"`

	// FloatingIP controls floating IP allocation for the uplink VNI.
	// +optional
	FloatingIP *GatewayFloatingIP `json:"floatingIP,omitempty"`

	// VPCRoutes defines explicit VPC routes to create for this gateway.
	// +optional
	VPCRoutes []VPCRouteSpec `json:"vpcRoutes,omitempty"`

	// PublicAddressRange controls VPC Public Address Range provisioning for the gateway.
	// When enabled, a PAR is allocated and an ingress routing table is created to route
	// the public CIDR block to the gateway's uplink VNI.
	// +optional
	PublicAddressRange *GatewayPublicAddressRange `json:"publicAddressRange,omitempty"`
}

// NetworkAttachment defines a LocalNet CUDN or UDN that the gateway router pod attaches to.
type NetworkAttachment struct {
	// Name is the CUDN or UDN name.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// Kind specifies whether this is a ClusterUserDefinedNetwork or UserDefinedNetwork.
	// +kubebuilder:validation:Enum=ClusterUserDefinedNetwork;UserDefinedNetwork
	Kind string `json:"kind"`

	// Namespace is the namespace of the UserDefinedNetwork. Required for UDN kind.
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// Address is the router's IP in CIDR notation on this network (e.g. "10.240.64.1/24").
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=18
	// +kubebuilder:validation:Pattern=`^[0-9]{1,3}(\.[0-9]{1,3}){3}(/[0-9]{1,2})?$`
	Address string `json:"address"`

	// DHCP provides per-network DHCP overrides.
	// +optional
	DHCP *NetworkDHCP `json:"dhcp,omitempty"`

	// DNS overrides the gateway's DNS forwarder settings for this network.
	// +optional
	DNS *NetworkDNS `json:"dns,omitempty"`
}

// VPCNetworkGatewayStatus defines the observed state of a VPCNetworkGateway.
type VPCNetworkGatewayStatus struct {
	// Phase is the current lifecycle phase of the gateway.
	Phase string `json:"phase,omitempty"` // Pending, Provisioning, Ready, Error

	// Message provides human-readable detail about the current status.
	Message string `json:"message,omitempty"`

	// UplinkVNIID is the VPC VNI ID allocated for the uplink interface.
	// Only populated when spec.uplink is set.
	// +optional
	UplinkVNIID string `json:"uplinkVNIID,omitempty"`

	// UplinkNetwork records the uplink network ("name/namespace") the uplink VNI
	// was created for. The operator replaces the VNI only when spec.uplink
	// points at a different network than this.
	// +optional
	UplinkNetwork string `json:"uplinkNetwork,omitempty"`

	// UplinkMAC is the MAC address of the uplink VNI.
	// Only populated when spec.uplink is set.
	// +optional
	UplinkMAC string `json:"uplinkMAC,omitempty"`

	// UplinkIP is the reserved IP address on the uplink VNI.
	// Only populated when spec.uplink is set.
	// +optional
	UplinkIP string `json:"uplinkIP,omitempty"`

	// UplinkAttached is true once the uplink VNI has been bound to the bare
	// metal server via a VLAN attachment (RYO mode). Without this binding the
	// VPC fabric does not carry the VNI's traffic.
	// +optional
	UplinkAttached bool `json:"uplinkAttached,omitempty"`

	// UplinkAttachmentID is the VPC VLAN attachment ID binding the uplink VNI
	// to the bare metal server (RYO mode). Teardown deletes by this ID so it
	// never touches another gateway's attachment.
	// +optional
	UplinkAttachmentID string `json:"uplinkAttachmentID,omitempty"`

	// UplinkBMServerID is the bare metal server the uplink VLAN attachment was
	// created on. Recorded so teardown targets the same server even if the
	// cluster's node set has changed since attach.
	// +optional
	UplinkBMServerID string `json:"uplinkBMServerID,omitempty"`

	// UplinkWorkerID is the ROVS worker (node name) the uplink VNI is attached
	// to via the containers API. ROVS mode only — RYO uses UplinkBMServerID,
	// which is a VPC bare metal server ID and not the same identifier.
	UplinkWorkerID string `json:"uplinkWorkerID,omitempty"`

	// RouteVNIID is the VPC VNI ID of the route VNI: a second VNI in the uplink
	// subnet, with infrastructure NAT and IP spoofing on, that carries the
	// traffic the VPC routes to the gateway. Only populated when
	// spec.uplink.vpcRoutes is set.
	// +optional
	RouteVNIID string `json:"routeVNIID,omitempty"`

	// RouteMAC is the MAC address of the route VNI.
	// +optional
	RouteMAC string `json:"routeMAC,omitempty"`

	// RouteIP is the reserved IP address on the route VNI.
	// +optional
	RouteIP string `json:"routeIP,omitempty"`

	// RouteAttached is true once the route VNI has been bound to the bare metal
	// server via a VLAN attachment (RYO mode).
	// +optional
	RouteAttached bool `json:"routeAttached,omitempty"`

	// RouteAttachmentID is the VPC VLAN attachment ID binding the route VNI to
	// the bare metal server (RYO mode).
	// +optional
	RouteAttachmentID string `json:"routeAttachmentID,omitempty"`

	// RouteBMServerID is the bare metal server the route VLAN attachment was
	// created on.
	// +optional
	RouteBMServerID string `json:"routeBMServerID,omitempty"`

	// RouteWorkerID is the ROVS worker (node name) the route VNI is attached to
	// via the containers API. ROVS mode only.
	// +optional
	RouteWorkerID string `json:"routeWorkerID,omitempty"`

	// FloatingIPID is the VPC floating IP resource ID.
	// Only populated when spec.uplink.floatingIP is set.
	// +optional
	FloatingIPID string `json:"floatingIPID,omitempty"`

	// FloatingIP is the public floating IP address assigned to the gateway.
	// Only populated when spec.uplink.floatingIP is set.
	// +optional
	FloatingIP string `json:"floatingIP,omitempty"`

	// FloatingIPAdopted is true when the floating IP came from spec.uplink.floatingIP.id
	// rather than being created by the operator. Teardown unbinds an adopted
	// floating IP and never deletes it.
	// +optional
	FloatingIPAdopted bool `json:"floatingIPAdopted,omitempty"`

	// VPCRouteIDs is the list of VPC route IDs created for this gateway.
	// +optional
	VPCRouteIDs []string `json:"vpcRouteIDs,omitempty"`

	// PublicAddressRangeID is the VPC PAR resource ID.
	// Only populated when spec.uplink.publicAddressRange.enabled is true.
	// +optional
	PublicAddressRangeID string `json:"publicAddressRangeID,omitempty"`

	// PublicAddressRangeCIDR is the allocated public CIDR block (e.g., "198.51.100.0/28").
	// Only populated when spec.uplink.publicAddressRange.enabled is true.
	// +optional
	PublicAddressRangeCIDR string `json:"publicAddressRangeCIDR,omitempty"`

	// PublicAddressRangeAdopted is true when the PAR came from
	// spec.uplink.publicAddressRange.id rather than being created by the
	// operator. Teardown leaves an adopted PAR in place.
	// +optional
	PublicAddressRangeAdopted bool `json:"publicAddressRangeAdopted,omitempty"`

	// IngressRoutingTableID is the ingress routing table ID for PAR traffic.
	// Only populated when spec.uplink.publicAddressRange.enabled is true.
	// +optional
	IngressRoutingTableID string `json:"ingressRoutingTableID,omitempty"`

	// PodName is the name of the router pod managed by this gateway.
	// +optional
	PodName string `json:"podName,omitempty"`

	// PodIP is the cluster IP address of the router pod.
	// +optional
	PodIP string `json:"podIP,omitempty"`

	// PodReady indicates whether the router pod is running and ready.
	PodReady bool `json:"podReady"`

	// Networks reports the status of each attached network.
	// +optional
	Networks []RouterNetworkStatus `json:"networks,omitempty"`

	// SyncStatus indicates whether the CR is in sync with the VPC API.
	// +optional
	SyncStatus string `json:"syncStatus,omitempty"`

	// LastSyncTime is the timestamp of the last successful sync.
	// +optional
	LastSyncTime *metav1.Time `json:"lastSyncTime,omitempty"`

	// DnsmasqState is what the operator applied to dnsmasq last time and any
	// drain in progress, as JSON. The operator writes and reads it; nothing else
	// should. It lives here, not on the ConfigMap, because namespace editors can
	// write the ConfigMap but not the status.
	// +optional
	DnsmasqState string `json:"dnsmasqState,omitempty"`

	// PublishedDNS is the DNS Services zone this gateway last wrote VM names
	// into. When spec.dns.publish names another zone, or none, the records in
	// this one are removed first.
	// +optional
	PublishedDNS *DNSPublish `json:"publishedDNS,omitempty"`

	// DrainUntil is when the gateway stops serving DHCP or DNS that the spec
	// switched off. For one lease time after the switch-off the segment keeps
	// answering, so guests holding the old settings do not lose service.
	// Empty when nothing is draining.
	// +optional
	DrainUntil *metav1.Time `json:"drainUntil,omitempty"`

	// Conditions represent the latest available observations of the gateway's state.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// HighAvailability reports the active and standby members. The flat uplink,
	// pod and floating IP fields above always describe the active member.
	// +optional
	HighAvailability *GatewayHAStatus `json:"highAvailability,omitempty"`

	// SiteHold is Warm or PilotLight while this cluster's VPCSite holds the
	// gateway back (no floating IP binding, VPC routes or ingress route); empty
	// when the gateway is live.
	// +optional
	SiteHold string `json:"siteHold,omitempty"`

	// FloatingIPHeld is true while the floating IP is unbound because the site
	// holds the gateway back. Only such a floating IP is bound again when the
	// site goes live; one unbound by hand stays unbound.
	// +optional
	FloatingIPHeld bool `json:"floatingIPHeld,omitempty"`

	// Tenant records what the operator admitted for this object on behalf of a
	// tenant. Nil for an object in a platform namespace.
	// +optional
	Tenant *TenantGrant `json:"tenant,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=vng
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Uplink",type=boolean,JSONPath=`.status.uplinkVNIID`,priority=1
// +kubebuilder:printcolumn:name="PodReady",type=boolean,JSONPath=`.status.podReady`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// VPCNetworkGateway is the Schema for the vpcnetworkgateways API.
// It is a combined gateway and router resource that manages both the VPC API
// resources (VNI, floating IP, VPC routes) and the router pod lifecycle.
type VPCNetworkGateway struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   VPCNetworkGatewaySpec   `json:"spec,omitempty"`
	Status VPCNetworkGatewayStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// VPCNetworkGatewayList contains a list of VPCNetworkGateway.
type VPCNetworkGatewayList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []VPCNetworkGateway `json:"items"`
}

func init() {
	SchemeBuilder.Register(&VPCNetworkGateway{}, &VPCNetworkGatewayList{})
}

// GatewayHA turns one router pod into an active and a standby pair.
type GatewayHA struct {
	// Mode is "ActiveStandby". "ActiveActive" is rejected: a floating IP, a
	// public address range and NAT can only be active/standby on VPC.
	// +kubebuilder:validation:Enum=ActiveStandby
	Mode string `json:"mode"`

	// Failback is "Manual" (default) or "Auto". Manual keeps the new active
	// until an admin switches back. Auto switches back once the preferred
	// member has been healthy for 5 minutes.
	// +kubebuilder:validation:Enum=Manual;Auto
	// +optional
	Failback string `json:"failback,omitempty"`

	// PreferredMember is 0 or 1. It is the first active member and the member
	// Failback Auto returns to.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=1
	// +optional
	PreferredMember int32 `json:"preferredMember,omitempty"`

	// Timing sets the failure detector. Defaults: 1s heartbeat, 3 misses.
	// +optional
	Timing *HATiming `json:"timing,omitempty"`

	// StateSync copies NAT connection state to the standby. On by default.
	// +optional
	StateSync *HAStateSync `json:"stateSync,omitempty"`
}

// HATiming sets how fast a dead member is noticed.
type HATiming struct {
	// HeartbeatInterval is the time between probes of each member. Minimum 500ms.
	// +optional
	HeartbeatInterval metav1.Duration `json:"heartbeatInterval,omitempty"`

	// FailureThreshold is how many missed probes mark a member Down. Minimum 2.
	// +optional
	FailureThreshold int32 `json:"failureThreshold,omitempty"`
}

// HAStateSync controls conntrack state sync to the standby.
type HAStateSync struct {
	Enabled bool `json:"enabled"`
}

// GatewayHAStatus is what the operator observed about the member pair.
type GatewayHAStatus struct {
	// ActiveMember is the index (0 or 1) of the member that carries traffic.
	ActiveMember int32 `json:"activeMember"`

	// Epoch goes up by one on every role change. A member refuses a role
	// request with a lower epoch than it has seen.
	Epoch int64 `json:"epoch"`

	// StandbyReady is true when the standby is attached and answers probes.
	StandbyReady bool `json:"standbyReady"`

	// +optional
	LastFailoverTime *metav1.Time `json:"lastFailoverTime,omitempty"`

	// LastFailoverReason is PodGone, NodeLost, ProbeFailed, Manual or Update
	// (a planned switch made before the active member is rebuilt).
	// +optional
	LastFailoverReason string `json:"lastFailoverReason,omitempty"`

	// +optional
	LastFailoverSeconds int32 `json:"lastFailoverSeconds,omitempty"`

	// FailoverStage is set while a failover is unfinished: "Segment" until the
	// new active member has taken the segment addresses, "VPC" until the floating
	// IP and the routes follow it. An operator that restarts resumes from it.
	// +optional
	FailoverStage string `json:"failoverStage,omitempty"`

	// Members holds one entry per member, indexed by member number.
	// +optional
	Members []HAMember `json:"members,omitempty"`
}

// HAMember is one router pod of the pair and its own uplink.
type HAMember struct {
	Index int32 `json:"index"`
	// +optional
	PodName string `json:"podName,omitempty"`
	// +optional
	NodeName string `json:"nodeName,omitempty"`
	// Role is Active, Standby or Down.
	Role  string `json:"role"`
	Ready bool   `json:"ready"`
	// +optional
	UplinkVNIID string `json:"uplinkVNIID,omitempty"`
	// +optional
	UplinkIP string `json:"uplinkIP,omitempty"`
	// +optional
	UplinkMAC string `json:"uplinkMAC,omitempty"`
	// +optional
	UplinkWorkerID string `json:"uplinkWorkerID,omitempty"`
	// PodIP is the member pod's cluster IP; the operator probes it.
	// +optional
	PodIP string `json:"podIP,omitempty"`
	// UplinkAttached, UplinkAttachmentID and UplinkBMServerID are this member's
	// uplink attachment identity (RYO mode); teardown uses them by ID.
	// +optional
	UplinkAttached bool `json:"uplinkAttached,omitempty"`
	// +optional
	UplinkAttachmentID string `json:"uplinkAttachmentID,omitempty"`
	// +optional
	UplinkBMServerID string `json:"uplinkBMServerID,omitempty"`
	// The Route fields are this member's route VNI (see the status field of the
	// same name); set only when spec.uplink.vpcRoutes is.
	// +optional
	RouteVNIID string `json:"routeVNIID,omitempty"`
	// +optional
	RouteIP string `json:"routeIP,omitempty"`
	// +optional
	RouteMAC string `json:"routeMAC,omitempty"`
	// +optional
	RouteWorkerID string `json:"routeWorkerID,omitempty"`
	// +optional
	RouteAttached bool `json:"routeAttached,omitempty"`
	// +optional
	RouteAttachmentID string `json:"routeAttachmentID,omitempty"`
	// +optional
	RouteBMServerID string `json:"routeBMServerID,omitempty"`
}
