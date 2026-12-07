package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// VPCLoadBalancer phases.
const (
	LBPhasePending      = "Pending"
	LBPhaseProvisioning = "Provisioning"
	LBPhaseReady        = "Ready"
	LBPhaseDegraded     = "Degraded"
	LBPhaseFailed       = "Failed"
)

// VPCLoadBalancer condition types.
const (
	LBConditionEngineReady      = "EngineReady"
	LBConditionMembersReachable = "MembersReachable"
	// LBConditionMembersRouteViaGateway is False when a transparent gateway
	// load balancer cannot know that its members reply through the gateway.
	LBConditionMembersRouteViaGateway = "MembersRouteViaGateway"
)

// LBPlacement says where the load balancer's address lives.
type LBPlacement struct {
	// Network is the CUDN whose VPC subnet hosts a VPC load balancer.
	// +optional
	Network string `json:"network,omitempty"`

	// SubnetID is a VPC subnet in the operator's VPC that hosts a VPC load
	// balancer. Set exactly one of network or subnetID.
	// +optional
	SubnetID string `json:"subnetID,omitempty"`

	// Gateway is the VPCNetworkGateway that runs the gateway engine.
	// +optional
	Gateway string `json:"gateway,omitempty"`

	// VIP is the virtual address on the segment (segment exposure).
	// +optional
	VIP string `json:"vip,omitempty"`
}

// LBTLS is the certificate of an https listener.
type LBTLS struct {
	// SecretsManagerCRN is the certificate in Secrets Manager (VPC engines).
	// +optional
	SecretsManagerCRN string `json:"secretsManagerCRN,omitempty"`

	// SecretRef names a TLS Secret in this namespace (gateway engine only).
	// +optional
	SecretRef string `json:"secretRef,omitempty"`
}

// LBMatch is what an L7 rule matches. Every field that is set must match.
type LBMatch struct {
	// +optional
	Host string `json:"host,omitempty"`
	// +optional
	Path string `json:"path,omitempty"`
	// Header is a header name; HeaderValue is the value it must have.
	// +optional
	Header string `json:"header,omitempty"`
	// +optional
	HeaderValue string `json:"headerValue,omitempty"`
}

// LBRule is one L7 rule of an http or https listener. Rules run in order.
type LBRule struct {
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	Match LBMatch `json:"match"`

	// +kubebuilder:validation:Enum=forward;redirect;reject
	Action string `json:"action"`

	// Pool is the pool a forward rule sends to.
	// +optional
	Pool string `json:"pool,omitempty"`

	// RedirectURL and RedirectCode are for a redirect rule.
	// +optional
	RedirectURL string `json:"redirectURL,omitempty"`
	// +optional
	RedirectCode int32 `json:"redirectCode,omitempty"`
}

// LBListener is one port the load balancer answers on.
type LBListener struct {
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// +kubebuilder:validation:Enum=tcp;udp;http;https
	Protocol string `json:"protocol"`

	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port"`

	// Pool is the default pool.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Pool string `json:"pool"`

	// +optional
	TLS *LBTLS `json:"tls,omitempty"`

	// +optional
	Rules []LBRule `json:"rules,omitempty"`

	// +optional
	MaxConnections int32 `json:"maxConnections,omitempty"`

	// +optional
	IdleTimeoutSeconds int32 `json:"idleTimeoutSeconds,omitempty"`
}

// LBStaticMember is a fixed address in a pool.
type LBStaticMember struct {
	Address string `json:"address"`
	// +optional
	Port int32 `json:"port,omitempty"`
	// +optional
	Weight int32 `json:"weight,omitempty"`
}

// LBMembers says which VMs are in a pool.
type LBMembers struct {
	// Selector picks VMs in this namespace by label.
	Selector metav1.LabelSelector `json:"selector"`

	// Network is the CUDN of the VM interface that supplies the address.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Network string `json:"network"`

	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port"`

	// Weight of each VM member; default 50.
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=100
	// +optional
	Weight int32 `json:"weight,omitempty"`

	// +optional
	Static []LBStaticMember `json:"static,omitempty"`
}

// LBMonitor is a pool's health check.
type LBMonitor struct {
	// +kubebuilder:validation:Enum=tcp;http;https;udp
	Type string `json:"type"`
	// +optional
	Path string `json:"path,omitempty"`
	// +optional
	Port int32 `json:"port,omitempty"`
	// +optional
	IntervalSeconds int32 `json:"intervalSeconds,omitempty"`
	// +optional
	TimeoutSeconds int32 `json:"timeoutSeconds,omitempty"`
	// +optional
	MaxRetries int32 `json:"maxRetries,omitempty"`
	// ExpectedCodes, for example "200-299".
	// +optional
	ExpectedCodes string `json:"expectedCodes,omitempty"`
}

// LBPool is a set of members and how traffic is spread over them.
type LBPool struct {
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// +kubebuilder:validation:Enum=tcp;udp;http;https
	Protocol string `json:"protocol"`

	// +kubebuilder:validation:Enum=round_robin;weighted_round_robin;least_connections
	// +kubebuilder:default=round_robin
	// +optional
	Algorithm string `json:"algorithm,omitempty"`

	// +kubebuilder:validation:Enum=none;source_ip;cookie
	// +optional
	Persistence string `json:"persistence,omitempty"`

	// +kubebuilder:validation:Enum=none;v1;v2
	// +optional
	ProxyProtocol string `json:"proxyProtocol,omitempty"`

	Members LBMembers `json:"members"`

	Monitor LBMonitor `json:"monitor"`

	// BackupPool is used when no member is healthy (gateway engine only).
	// +optional
	BackupPool string `json:"backupPool,omitempty"`
}

// VPCLoadBalancerSpec is the desired load balancer.
// +kubebuilder:validation:XValidation:rule="self.exposure == 'segment' || has(self.placement.gateway) || has(self.placement.network) != has(self.placement.subnetID)",message="set exactly one of placement.network or placement.subnetID"
type VPCLoadBalancerSpec struct {
	// Exposure says who connects. Only public creates a public address. It has
	// no default, so an omission cannot put a VM on the internet.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Enum=public;vpc;segment
	Exposure string `json:"exposure"`

	// Engine is the data plane. auto picks one from exposure and protocols.
	// +kubebuilder:validation:Enum=auto;vpc-alb;gateway
	// +kubebuilder:default=auto
	// +optional
	Engine string `json:"engine,omitempty"`

	Placement LBPlacement `json:"placement"`

	// +kubebuilder:validation:MinItems=1
	Listeners []LBListener `json:"listeners"`

	// +kubebuilder:validation:MinItems=1
	Pools []LBPool `json:"pools"`

	// SourceNAT is automap or transparent (gateway engine only).
	// +kubebuilder:validation:Enum=automap;transparent
	// +optional
	SourceNAT string `json:"sourceNAT,omitempty"`

	// SecurityGroupIDs go on a VPC load balancer. They must be in the
	// operator's VPC.
	// +optional
	SecurityGroupIDs []string `json:"securityGroupIDs,omitempty"`
}

// LBVPCStatus is the VPC load balancer as the VPC reports it.
type LBVPCStatus struct {
	ID                 string   `json:"id,omitempty"`
	Name               string   `json:"name,omitempty"`
	Hostname           string   `json:"hostname,omitempty"`
	PrivateIPs         []string `json:"privateIPs,omitempty"`
	PublicIPs          []string `json:"publicIPs,omitempty"`
	ProvisioningStatus string   `json:"provisioningStatus,omitempty"`
	Listeners          []string `json:"listeners,omitempty"`
}

// LBGatewayStatus is where a gateway load balancer listens.
type LBGatewayStatus struct {
	// Name is the VPCNetworkGateway.
	Name string `json:"name"`
	// Address is the VIP, the gateway's address on the network, or its
	// floating IP for a public load balancer.
	Address string `json:"address,omitempty"`
	// Reachable says who can reach the address: segment, vpc or internet.
	Reachable string `json:"reachable,omitempty"`
}

// LBMemberStatus is one member and its health.
type LBMemberStatus struct {
	// VM is the VPCVirtualMachine name; empty for a static member.
	VM      string `json:"vm,omitempty"`
	Address string `json:"address"`
	Port    int32  `json:"port"`
	Weight  int32  `json:"weight"`
	// Health is ok, faulted or unknown.
	Health string `json:"health"`
}

// LBPoolStatus lists a pool's members.
type LBPoolStatus struct {
	Name    string           `json:"name"`
	Members []LBMemberStatus `json:"members,omitempty"`
}

// VPCLoadBalancerStatus is the observed state.
type VPCLoadBalancerStatus struct {
	// +optional
	Phase string `json:"phase,omitempty"`
	// +optional
	Message string `json:"message,omitempty"`
	// Engine is the data plane in use.
	// +optional
	Engine string `json:"engine,omitempty"`
	// Tenant records what the operator admitted for this load balancer on
	// behalf of a tenant. Only the operator writes it.
	// +optional
	Tenant *TenantGrant `json:"tenant,omitempty"`
	// +optional
	VPCLoadBalancer *LBVPCStatus `json:"vpcLoadBalancer,omitempty"`
	// Gateway is set for the gateway engine.
	// +optional
	Gateway *LBGatewayStatus `json:"gateway,omitempty"`
	// +optional
	Pools []LBPoolStatus `json:"pools,omitempty"`
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=vlb
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Exposure",type=string,JSONPath=`.spec.exposure`
// +kubebuilder:printcolumn:name="Engine",type=string,JSONPath=`.status.engine`
// +kubebuilder:printcolumn:name="Address",type=string,JSONPath=`.status.vpcLoadBalancer.hostname`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// VPCLoadBalancer is a load balancer whose pools follow VMs by label.
type VPCLoadBalancer struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   VPCLoadBalancerSpec   `json:"spec,omitempty"`
	Status VPCLoadBalancerStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// VPCLoadBalancerList contains a list of VPCLoadBalancer.
type VPCLoadBalancerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []VPCLoadBalancer `json:"items"`
}

func init() {
	SchemeBuilder.Register(&VPCLoadBalancer{}, &VPCLoadBalancerList{})
}
