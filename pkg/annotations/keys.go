package annotations

import "strings"

const (
	// Prefix for all operator-managed annotations
	Prefix = "vpc.rovs.ibm.com/"

	// PSKSecretLabel marks a Secret as one a VPCSiteVPN may use as a pre-shared
	// key. The operator reads no other Secret, so a VPCSiteVPN author cannot
	// send an unrelated Secret's value to a peer.
	PSKSecretLabel = Prefix + "psk"

	// VPNCertSecretLabel marks a kubernetes.io/tls Secret as one a VPCSiteVPN
	// may use as its own certificate and key, for the same reason as PSKSecretLabel.
	VPNCertSecretLabel = Prefix + "vpn-cert"

	// ACLLogging is the OVN-Kubernetes annotation that turns on ACL logging.
	// OVN reads it on a Namespace only.
	ACLLogging = "k8s.ovn.org/acl-logging"

	// ACLLoggingOwner marks a Namespace whose ACLLogging annotation this
	// operator set, so the operator never changes or removes one it did not set.
	ACLLoggingOwner = Prefix + "acl-logging-owner"

	// ── CUDN Annotations (admin-provided) ──

	// Zone is the VPC zone for the subnet (e.g., "us-south-1")
	Zone = Prefix + "zone"

	// CIDR is the IPv4 CIDR block for the VPC subnet (e.g., "10.240.64.0/24")
	CIDR = Prefix + "cidr"

	// VPCID is the VPC ID in which to create the subnet
	VPCID = Prefix + "vpc-id"

	// VLANID is the VLAN ID for OVN LocalNet and bare metal VLAN attachments
	VLANID = Prefix + "vlan-id"

	// SecurityGroupIDs is a comma-separated list of pre-existing security group IDs
	SecurityGroupIDs = Prefix + "security-group-ids"

	// ACLID is the pre-existing network ACL ID for the VPC subnet
	ACLID = Prefix + "acl-id"

	// PublicGatewayID is the pre-existing public gateway ID for outbound internet (optional)
	PublicGatewayID = Prefix + "public-gateway-id"

	// ── CUDN Annotations (operator-managed status) ──

	// SubnetID is the VPC subnet ID created by the operator
	SubnetID = Prefix + "subnet-id"

	// SubnetName is the human-readable VPC subnet name (e.g. "rovs-<cluster>-<network>")
	SubnetName = Prefix + "subnet-name"

	// SubnetStatus is the current status of the VPC subnet ("active", "pending", "error")
	SubnetStatus = Prefix + "subnet-status"

	// SubnetError holds an error message when subnet creation fails (e.g. CIDR mismatch)
	SubnetError = Prefix + "subnet-error"

	// ExistingSubnetID is an admin-provided VPC subnet ID to adopt read-only
	// instead of creating a new subnet. When set, CIDR is derived from the subnet.
	ExistingSubnetID = Prefix + "existing-subnet-id"

	// SubnetAdopted is set to "true" when the operator adopted a subnet it did
	// not create; teardown must not delete such a subnet.
	SubnetAdopted = Prefix + "subnet-adopted"

	// SubnetDeleteAttempts counts how many times CUDN/UDN teardown has requeued
	// waiting for the subnet's active reserved IPs to clear before giving up.
	SubnetDeleteAttempts = Prefix + "subnet-delete-attempts"

	// VLANAttachments maps node names to VLAN attachment IDs ("node1:att-id-1,node2:att-id-2")
	VLANAttachments = Prefix + "vlan-attachments"

	// NNCPName is the name of the NNCP created for OVN bridge-mappings
	NNCPName = Prefix + "nncp-name"
)

// RequiredLocalNetAnnotations lists all annotations that must be present on a
// LocalNet CUDN/UDN for the operator to provision VPC resources.
// Note: VPC ID and zone are now operator-level config (VPC_ID and VPC_ZONE env vars),
// not per-CUDN annotations.
var RequiredLocalNetAnnotations = []string{
	CIDR,
	VLANID,
	SecurityGroupIDs,
	ACLID,
}

// RequiredCUDNAnnotations is an alias for backwards compatibility.
var RequiredCUDNAnnotations = RequiredLocalNetAnnotations

// HasAny reports whether the given annotation set contains at least one
// operator-managed annotation (any key with the vpc.rovs.ibm.com/ prefix).
// LocalNet CUDNs that carry none of our annotations are not opted into VPC
// provisioning and should be skipped (common on shared/multi-tenant clusters).
func HasAny(annots map[string]string) bool {
	for k := range annots {
		if strings.HasPrefix(k, Prefix) {
			return true
		}
	}
	return false
}

// RequiredLayer2Annotations lists annotations required for Layer2 networks.
// Layer2 networks don't need VPC resources, so this is empty.
var RequiredLayer2Annotations = []string{}
