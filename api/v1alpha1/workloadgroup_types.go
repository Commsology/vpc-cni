package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// WorkloadGroupSpec says who is a member of a group. A VPCVirtualMachine, or a
// KubeVirt VirtualMachine that no VPCVirtualMachine made, is a member when it
// passes every limit that is set.
type WorkloadGroupSpec struct {
	// Tenant, when set, makes this a tenant's group. A tenant group must list
	// its namespaces, and every one must belong to the tenant. Empty means a
	// platform group. Only the platform admin and the BFF write this field.
	// +optional
	Tenant string `json:"tenant,omitempty"`

	// Selector matches the labels of a VPCVirtualMachine, or of a KubeVirt
	// VirtualMachine that no VPCVirtualMachine made. No selector selects no VMs.
	// +optional
	Selector *metav1.LabelSelector `json:"selector,omitempty"`

	// Namespaces limits the search to these namespaces. Empty means all.
	// +optional
	// +kubebuilder:validation:MaxItems=64
	Namespaces []string `json:"namespaces,omitempty"`

	// Networks limits members to VMs attached to these networks: secondary
	// CUDN or UDN names, "<namespace>/<name>" for a primary user-defined
	// network, or "default" for the pod network. A bare name also matches a
	// primary user-defined network of that name in any namespace. Empty means any.
	// +optional
	// +kubebuilder:validation:MaxItems=64
	Networks []string `json:"networks,omitempty"`

	// CIDRs are fixed IPv4 addresses that belong to the group, for things that are not VMs.
	// +optional
	// +kubebuilder:validation:MaxItems=64
	// +kubebuilder:validation:items:Pattern=`^((25[0-5]|2[0-4][0-9]|1?[0-9]?[0-9])\.){3}(25[0-5]|2[0-4][0-9]|1?[0-9]?[0-9])/(3[0-2]|[12]?[0-9])$`
	CIDRs []string `json:"cidrs,omitempty"`
}

// GroupMember is one VM on one network.
type GroupMember struct {
	// VM is the VPCVirtualMachine or VirtualMachine name.
	VM        string `json:"vm"`
	Namespace string `json:"namespace"`
	// Network is the name of the network the address is on: a secondary CUDN
	// or UDN name, "<namespace>/<name>" for a primary user-defined network, or
	// "default" for the pod network. Empty while a primary network is not known yet.
	Network string `json:"network"`
	// Primary is true for the pod network or a primary user-defined network.
	// +optional
	Primary bool `json:"primary,omitempty"`
	// IP is empty while the VM has no address yet.
	// +optional
	IP string `json:"ip,omitempty"`
	// Pending is true while the VM has no address. A pending member never
	// appears in a rule.
	// +optional
	Pending bool `json:"pending,omitempty"`
}

// WorkloadGroupStatus is the observed membership.
type WorkloadGroupStatus struct {
	// +optional
	Members []GroupMember `json:"members,omitempty"`

	// Conditions are Ready and InUse.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster,shortName=wlg
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="Ready")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// WorkloadGroup is a set of VMs chosen by label, for use in firewall rules.
type WorkloadGroup struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   WorkloadGroupSpec   `json:"spec,omitempty"`
	Status WorkloadGroupStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// WorkloadGroupList contains a list of WorkloadGroup.
type WorkloadGroupList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []WorkloadGroup `json:"items"`
}

func init() {
	SchemeBuilder.Register(&WorkloadGroup{}, &WorkloadGroupList{})
}
