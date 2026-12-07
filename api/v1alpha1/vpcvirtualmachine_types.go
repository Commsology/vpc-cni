package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// VPCVMIPConfig controls IP assignment for one VM network attachment.
type VPCVMIPConfig struct {
	// Mode is "auto" (default) or "static".
	//   LocalNet auto   -> VPC auto-reserves an IP.
	//   LocalNet static -> reserved IP created at Address.
	//   Layer2   auto   -> OVN DHCP assigns (needs an IPAM-Enabled network).
	//   Layer2   static -> cloud-init sets Address/PrefixLength/Gateway.
	// +kubebuilder:validation:Enum=auto;static
	// +optional
	Mode string `json:"mode,omitempty"`
	// Address is the requested IP. LocalNet static: the reserved IP address.
	// Layer2 static: the guest IP.
	// +optional
	Address string `json:"address,omitempty"`
	// PrefixLength and Gateway apply only to Layer2 static; LocalNet derives
	// both from the VPC subnet.
	// +optional
	PrefixLength int `json:"prefixLength,omitempty"`
	// +optional
	Gateway string `json:"gateway,omitempty"`
}

// VPCVMNetwork is one LocalNet attachment to add to the generated VM.
type VPCVMNetwork struct {
	// Name is the logical network name; becomes the generated interface/network name.
	// +kubebuilder:validation:Required
	Name string `json:"name"`
	// CUDNRef is the LocalNet ClusterUserDefinedNetwork to attach to. Subnet, VLAN,
	// and VPC are read from its vpc.rovs.ibm.com/* annotations.
	// +kubebuilder:validation:Required
	CUDNRef string `json:"cudnRef"`
	// FloatingIP requests a floating IP for this interface.
	// +optional
	FloatingIP bool `json:"floatingIP,omitempty"`
	// SecurityGroups is an optional list of VPC security group IDs.
	// +optional
	SecurityGroups []string `json:"securityGroups,omitempty"`
	// IPConfig controls how this attachment gets its IP. Nil = auto
	// (LocalNet: VPC auto-reserves; Layer2: OVN DHCP).
	// +optional
	IPConfig *VPCVMIPConfig `json:"ipConfig,omitempty"`
	// DHCPOptions are extra DHCP options for this attachment, served by a
	// gateway that binds VMs. Same form as spec.dhcp.options.custom on the gateway.
	// +optional
	// +kubebuilder:validation:MaxItems=16
	// +kubebuilder:validation:items:MaxLength=128
	// +kubebuilder:validation:items:Pattern=`^(dhcp-option=)?(option6?:[a-z][a-z0-9-]*|[0-9]{1,3})(,[A-Za-z0-9._:/-]+)*$`
	DHCPOptions []string `json:"dhcpOptions,omitempty"`
}

// VPCVirtualMachineSpec is the desired state.
type VPCVirtualMachineSpec struct {
	// VirtualMachineTemplate is an opaque kubevirt.io/v1 VirtualMachine spec,
	// authored WITHOUT the VPC interfaces/networks. The controller injects those.
	// +kubebuilder:pruning:PreserveUnknownFields
	VirtualMachineTemplate runtime.RawExtension `json:"virtualMachineTemplate"`
	// Networks are the VPC LocalNet attachments to add.
	// +kubebuilder:validation:MinItems=1
	Networks []VPCVMNetwork `json:"networks"`
}

// VPCVMNetworkStatus reports per-network provisioning state.
type VPCVMNetworkStatus struct {
	Name         string `json:"name"`
	VNIName      string `json:"vniName,omitempty"`
	MAC          string `json:"mac,omitempty"`
	IP           string `json:"ip,omitempty"`
	Attached     bool   `json:"attached,omitempty"`
	FIPAddress   string `json:"fipAddress,omitempty"`
	AttachmentID string `json:"attachmentID,omitempty"`
	BMServerID   string `json:"bmServerID,omitempty"`
}

// VPCVirtualMachineStatus is the observed state.
type VPCVirtualMachineStatus struct {
	// +kubebuilder:validation:Enum=Pending;Provisioning;Ready;Failed
	Phase              string               `json:"phase,omitempty"`
	Networks           []VPCVMNetworkStatus `json:"networks,omitempty"`
	VirtualMachineName string               `json:"virtualMachineName,omitempty"`
	Conditions         []metav1.Condition   `json:"conditions,omitempty"`

	// Tenant records what the operator admitted for this object on behalf of a
	// tenant. Nil for an object in a platform namespace.
	// +optional
	Tenant *TenantGrant `json:"tenant,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=vvm
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="VM",type=string,JSONPath=`.status.virtualMachineName`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// VPCVirtualMachine provisions VPC networking and generates an owned KubeVirt VM.
type VPCVirtualMachine struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec              VPCVirtualMachineSpec   `json:"spec,omitempty"`
	Status            VPCVirtualMachineStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// VPCVirtualMachineList contains a list of VPCVirtualMachine.
type VPCVirtualMachineList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []VPCVirtualMachine `json:"items"`
}

func init() {
	SchemeBuilder.Register(&VPCVirtualMachine{}, &VPCVirtualMachineList{})
}
