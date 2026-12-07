package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Firewall categories, in the order they run.
const (
	FWCategoryEmergency      = "Emergency"
	FWCategoryInfrastructure = "Infrastructure"
	FWCategoryEnvironment    = "Environment"
	FWCategoryApplication    = "Application"
	FWCategoryDefault        = "Default"
)

// States of one rule on one layer.
const (
	FWStateEnforced       = "Enforced"
	FWStatePending        = "Pending"
	FWStateNotEnforceable = "NotEnforceable"
)

// FWLayerOVN is the OVN layer: MultiNetworkPolicy on the VM's port.
const FWLayerOVN = "OVN"

// FWLayerVPCSG is the VPC layer: one security group per network.
const FWLayerVPCSG = "VPC SG"

// Values of FWRule.Enforce.
const (
	// FWEnforceAuto enforces the rule on OVN only.
	FWEnforceAuto = "Auto"
	// FWEnforcePerimeter also enforces the rule at the VPC, on the network's security group.
	FWEnforcePerimeter = "PerimeterToo"
)

// FWPeer is who a rule talks to. Set exactly one of Group, CIDR and Any.
type FWPeer struct {
	// Group is the name of a WorkloadGroup.
	// +optional
	Group string `json:"group,omitempty"`
	// CIDR is an IPv4 range.
	// +optional
	// +kubebuilder:validation:Pattern=`^((25[0-5]|2[0-4][0-9]|1?[0-9]?[0-9])\.){3}(25[0-5]|2[0-4][0-9]|1?[0-9]?[0-9])/(3[0-2]|[12]?[0-9])$`
	CIDR string `json:"cidr,omitempty"`
	// Any means every IPv4 address.
	// +optional
	Any bool `json:"any,omitempty"`
}

// FWService is a protocol and a port or port range.
// +kubebuilder:validation:XValidation:rule="!has(self.endPort) || self.endPort >= self.port",message="endPort must not be below port"
type FWService struct {
	// +kubebuilder:validation:Enum=TCP;UDP;SCTP
	Protocol string `json:"protocol"`
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port"`
	// EndPort, with Port, makes a range.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	EndPort *int32 `json:"endPort,omitempty"`
}

// FWRule is one line of a policy.
type FWRule struct {
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=63
	Name string `json:"name"`
	// +kubebuilder:validation:Enum=allow;deny
	Action string `json:"action"`
	// +kubebuilder:validation:Enum=in;out;both
	Direction string `json:"direction"`
	// Peers are the other end of the traffic: the source for in, the destination for out.
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	Peers []FWPeer `json:"peers"`
	// Services limit the rule. Empty means all protocols, including ICMP.
	// +optional
	// +kubebuilder:validation:MaxItems=64
	Services []FWService `json:"services,omitempty"`
	// Disabled keeps the rule in the list and leaves it out of enforcement.
	// +optional
	Disabled bool `json:"disabled,omitempty"`
	// Enforce picks the layers. Auto is OVN only. PerimeterToo also turns on the VPC
	// security group for the network, which stops inbound traffic before it reaches the host.
	// +kubebuilder:validation:Enum=Auto;PerimeterToo
	// +kubebuilder:default=Auto
	// +optional
	Enforce string `json:"enforce,omitempty"`
}

// FWLogging sets the OVN audit-log level for allowed and denied connections.
// OVN reads it on the Namespace, so it covers every VM port in each namespace
// that holds a VM the policy applies to, not one rule. Leave a level empty to
// not log that verdict.
type FWLogging struct {
	// Allow is the level for allowed connections.
	// +kubebuilder:validation:Enum=alert;warning;notice;info;debug
	// +optional
	Allow string `json:"allow,omitempty"`
	// Deny is the level for denied connections.
	// +kubebuilder:validation:Enum=alert;warning;notice;info;debug
	// +optional
	Deny string `json:"deny,omitempty"`
}

// FirewallPolicySpec is an ordered list of rules for the VMs of some groups.
// +kubebuilder:validation:XValidation:rule="self.category != 'Default' || has(self.defaultAction)",message="a Default policy must set defaultAction"
// +kubebuilder:validation:XValidation:rule="self.category == 'Default' || !has(self.defaultAction)",message="defaultAction is only for the Default category; it is ignored in any other"
// +kubebuilder:validation:XValidation:rule="!has(self.defaultAction) || self.defaultAction != 'deny' || (has(self.acknowledge) && self.acknowledge)",message="a default deny needs acknowledge: true, because it blocks every VM it applies to that no rule allows"
type FirewallPolicySpec struct {
	// Tenant, when set, makes this a tenant's policy. It may use the
	// Application category only, protect and name only the tenant's own groups,
	// and never put a VPC security group on a shared network. Empty means a
	// platform policy. Only the platform admin and the BFF write this field.
	// +optional
	Tenant string `json:"tenant,omitempty"`
	// Category sets the global order.
	// +kubebuilder:validation:Enum=Emergency;Infrastructure;Environment;Application;Default
	Category string `json:"category"`
	// Sequence orders policies inside a category. Lower runs first.
	Sequence int32 `json:"sequence"`
	// AppliedTo are the groups whose VMs get these rules. It is required and never means "everything".
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:MaxItems=64
	AppliedTo []string `json:"appliedTo"`
	// DefaultAction is what a Default policy does with traffic no rule matched.
	// +kubebuilder:validation:Enum=allow;deny
	// +optional
	DefaultAction string `json:"defaultAction,omitempty"`
	// Acknowledge confirms a default deny.
	// +optional
	Acknowledge bool `json:"acknowledge,omitempty"`
	// Suspended removes this policy's enforcement and keeps the object.
	// +optional
	Suspended bool `json:"suspended,omitempty"`
	// Logging turns on OVN connection logging in every namespace that holds a
	// VM this policy applies to. It is per namespace, not per rule: every VM
	// in the namespace is logged.
	// +optional
	Logging *FWLogging `json:"logging,omitempty"`
	// +optional
	// +kubebuilder:validation:MaxItems=200
	Rules []FWRule `json:"rules,omitempty"`
}

// FWLayerStatus is the state of one rule on one layer.
type FWLayerStatus struct {
	Layer string `json:"layer"`
	// +kubebuilder:validation:Enum=Enforced;Pending;NotEnforceable
	State string `json:"state"`
	// Reason says why a layer is Pending or NotEnforceable.
	// +optional
	Reason string `json:"reason,omitempty"`
	// Objects are the names of the objects that enforce the rule on this layer.
	// +optional
	Objects []string `json:"objects,omitempty"`
}

// FWRuleStatus is the state of one rule on every layer.
type FWRuleStatus struct {
	Name string `json:"name"`
	// +optional
	Layers []FWLayerStatus `json:"layers,omitempty"`
}

// FirewallPolicyStatus is the observed state.
type FirewallPolicyStatus struct {
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// +optional
	Rules []FWRuleStatus `json:"rules,omitempty"`
	// DefaultAction is the state of a default deny on the OVN layer. It is
	// set only for a Default policy that denies; an absent value means the
	// default deny is enforced (or there is none).
	// +optional
	DefaultAction *FWLayerStatus `json:"defaultAction,omitempty"`
	// Conditions are Ready, Invalid and Conflict.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=fwp
// +kubebuilder:printcolumn:name="Category",type=string,JSONPath=`.spec.category`
// +kubebuilder:printcolumn:name="Sequence",type=integer,JSONPath=`.spec.sequence`
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// FirewallPolicy is an ordered set of firewall rules over groups.
type FirewallPolicy struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   FirewallPolicySpec   `json:"spec,omitempty"`
	Status FirewallPolicyStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// FirewallPolicyList contains a list of FirewallPolicy.
type FirewallPolicyList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []FirewallPolicy `json:"items"`
}

func init() {
	SchemeBuilder.Register(&FirewallPolicy{}, &FirewallPolicyList{})
}
