package vpc

import "testing"

// Both bare metal attachment paths create a VNI inline. Without a resource
// group the VPC API falls back to the caller's default group, which a scoped
// service ID cannot use.

func TestBuildVLANAttachmentVNIPrototype_SetsResourceGroup(t *testing.T) {
	p := buildVLANAttachmentVNIPrototype(CreateVLANAttachmentOptions{SubnetID: "subnet-1"}, "rg-1")

	if got := resourceGroupIDOf(t, p.ResourceGroup); got != "rg-1" {
		t.Errorf("ResourceGroup = %q, want rg-1", got)
	}
}

func TestBuildVMAttachmentVNIPrototype_SetsResourceGroup(t *testing.T) {
	p := buildVMAttachmentVNIPrototype(CreateVMAttachmentOptions{SubnetID: "subnet-1", VNIName: "vni"}, "rg-1")

	if got := resourceGroupIDOf(t, p.ResourceGroup); got != "rg-1" {
		t.Errorf("ResourceGroup = %q, want rg-1", got)
	}
}

func TestBuildVMAttachmentVNIPrototype_OmitsResourceGroupWhenUnset(t *testing.T) {
	p := buildVMAttachmentVNIPrototype(CreateVMAttachmentOptions{SubnetID: "subnet-1", VNIName: "vni"}, "")

	if p.ResourceGroup != nil {
		t.Errorf("ResourceGroup = %v, want nil", p.ResourceGroup)
	}
}
