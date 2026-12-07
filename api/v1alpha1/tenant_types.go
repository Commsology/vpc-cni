package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TenantAllow lists what a tenant's namespaces may use. A resource that is not
// on a list is refused before any VPC call.
type TenantAllow struct {
	// Networks are the cluster-wide networks (CUDNs) only this tenant may use.
	// +optional
	Networks []string `json:"networks,omitempty"`

	// SharedNetworks are cluster-wide networks that more than one tenant may use.
	// +optional
	SharedNetworks []string `json:"sharedNetworks,omitempty"`

	// SecurityGroupIDs are the VPC security groups the tenant may use.
	// +optional
	SecurityGroupIDs []string `json:"securityGroupIDs,omitempty"`

	// FloatingIPIDs are existing floating IPs the tenant may re-use.
	// +optional
	FloatingIPIDs []string `json:"floatingIPIDs,omitempty"`

	// PublicAddressRangeIDs are existing public address ranges the tenant may re-use.
	// +optional
	PublicAddressRangeIDs []string `json:"publicAddressRangeIDs,omitempty"`

	// SubnetIDs are VPC subnets a load balancer may be placed on by ID. A
	// placement by network name needs no entry here; this list is for a subnet
	// that no network of the tenant owns.
	// +optional
	SubnetIDs []string `json:"subnetIDs,omitempty"`

	// VPNGatewayIDs are existing VPC VPN gateways a site VPN may adopt.
	// +optional
	VPNGatewayIDs []string `json:"vpnGatewayIDs,omitempty"`

	// AddressSpace lists the IPv4 CIDRs the tenant's own networks must sit in.
	// Two tenants' address spaces may not overlap: the older tenant keeps the
	// overlapping range and the newer gets a Conflict.
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:Pattern=`^((25[0-5]|2[0-4][0-9]|1?[0-9]?[0-9])\.){3}(25[0-5]|2[0-4][0-9]|1?[0-9]?[0-9])/(3[0-2]|[12]?[0-9])$`
	// +optional
	AddressSpace []string `json:"addressSpace,omitempty"`

	// VLANRange limits the VLAN IDs of the tenant's own networks. Two tenants'
	// ranges may not overlap.
	// +optional
	VLANRange *VLANRange `json:"vlanRange,omitempty"`
}

// VLANRange is a closed range of VLAN IDs.
// +kubebuilder:validation:XValidation:rule="self.min <= self.max",message="min must not be above max"
type VLANRange struct {
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=500
	Min int32 `json:"min"`
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=500
	Max int32 `json:"max"`
}

// TenantQuota caps what a tenant may hold. A nil field means no limit; zero
// means none allowed.
type TenantQuota struct {
	// +kubebuilder:validation:Minimum=0
	// +optional
	VMs *int32 `json:"vms,omitempty"`

	// +kubebuilder:validation:Minimum=0
	// +optional
	Gateways *int32 `json:"gateways,omitempty"`

	// +kubebuilder:validation:Minimum=0
	// +optional
	VNIs *int32 `json:"vnis,omitempty"`

	// +kubebuilder:validation:Minimum=0
	// +optional
	FloatingIPs *int32 `json:"floatingIPs,omitempty"`

	// +kubebuilder:validation:Minimum=0
	// +optional
	PublicAddressRanges *int32 `json:"publicAddressRanges,omitempty"`

	// +kubebuilder:validation:Minimum=0
	// +optional
	LoadBalancers *int32 `json:"loadBalancers,omitempty"`

	// +kubebuilder:validation:Minimum=0
	// +optional
	SiteVPNs *int32 `json:"siteVPNs,omitempty"`
	// Networks caps the networks the tenant makes itself.
	// +kubebuilder:validation:Minimum=0
	// +optional
	Networks *int32 `json:"networks,omitempty"`
}

// TenantMember links one user, group or service account to a tenant.
// +kubebuilder:validation:XValidation:rule="self.kind != 'ServiceAccount' || (has(self.namespace) && size(self.namespace) > 0)",message="a ServiceAccount member needs a namespace"
type TenantMember struct {
	// Kind is User, Group or ServiceAccount.
	// +kubebuilder:validation:Enum=User;Group;ServiceAccount
	Kind string `json:"kind"`

	// Name is the user, group or service account name.
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// Namespace is the service account's namespace. It is used for ServiceAccount only.
	// +optional
	Namespace string `json:"namespace,omitempty"`

	// Role is admin (create, change and delete the tenant's own objects) or
	// viewer (read only).
	// +kubebuilder:validation:Enum=admin;viewer
	Role string `json:"role"`
}

// TenantSpec defines a set of namespaces with allow lists and quotas.
type TenantSpec struct {
	// Namespaces are the namespaces this tenant owns.
	// +kubebuilder:validation:MinItems=1
	Namespaces []string `json:"namespaces"`

	// Allow lists what the tenant may use.
	// +optional
	Allow TenantAllow `json:"allow,omitempty"`

	// Quota caps what the tenant may hold.
	// +optional
	Quota TenantQuota `json:"quota,omitempty"`

	// Members are the people and service accounts that use the console for this
	// tenant. With no members, nobody is linked to the tenant and only platform
	// admins use the console. Only a platform admin edits a Tenant.
	// +kubebuilder:validation:MaxItems=200
	// +optional
	Members []TenantMember `json:"members,omitempty"`

	// DryRun makes the Tenant report what it would refuse in status.wouldRefuse
	// and change nothing.
	// +optional
	DryRun bool `json:"dryRun,omitempty"`
}

// AccountHeadroom is what is left of the shared account limits.
type AccountHeadroom struct {
	// FloatingIPs is the number of floating IPs a tenant create may still take
	// in the cluster's zone. The platform reserve is already subtracted.
	// +optional
	FloatingIPs *int32 `json:"floatingIPs,omitempty"`

	// PublicAddressRanges is the number of public address ranges a tenant
	// create may still take in the region.
	// +optional
	PublicAddressRanges *int32 `json:"publicAddressRanges,omitempty"`

	// LoadBalancers is the number of VPC load balancers a tenant create may
	// still take in the region.
	// +optional
	LoadBalancers *int32 `json:"loadBalancers,omitempty"`

	// SiteVPNs is the number of VPC VPN gateways a tenant create may still take
	// in the cluster's zone and region, whichever is lower.
	// +optional
	SiteVPNs *int32 `json:"siteVPNs,omitempty"`

	// CheckedAt is when the headroom was last read from the VPC API.
	// +optional
	CheckedAt *metav1.Time `json:"checkedAt,omitempty"`
}

// TenantStatus reports what a tenant holds and what it would be refused.
type TenantStatus struct {
	// Used is what the tenant's namespaces hold now.
	// +optional
	Used TenantCounts `json:"used,omitempty"`

	// Headroom is what is left of the shared account limits.
	// +optional
	Headroom AccountHeadroom `json:"headroom,omitempty"`

	// WouldRefuse lists, in dry run, the objects that would be refused.
	// +optional
	WouldRefuse []string `json:"wouldRefuse,omitempty"`

	// Untagged lists resources of this tenant that carry no tenant tag yet.
	// +optional
	Untagged []string `json:"untagged,omitempty"`

	// Conditions are Ready, Conflict, Overcommitted, OverQuota and UntaggedResources.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=tnt
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`
// +kubebuilder:validation:XValidation:rule="size(self.metadata.name) <= 63",message="tenant name must be at most 63 characters"
// +kubebuilder:validation:XValidation:rule="!self.metadata.name.contains('--')",message="tenant name must not contain two dashes in a row: firewall objects are named <tenant>--<name>"

// Tenant is the Schema for the tenants API. It groups namespaces and limits
// what they may use and how much.
type Tenant struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   TenantSpec   `json:"spec,omitempty"`
	Status TenantStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// TenantList contains a list of Tenant.
type TenantList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Tenant `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Tenant{}, &TenantList{})
}
