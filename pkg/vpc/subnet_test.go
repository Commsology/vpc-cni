package vpc

import (
	"testing"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

func TestSubnetFromSDK_PublicGateway(t *testing.T) {
	id := "pgw-1"
	name := "pgw-fra"
	s := subnetFromSDK(&vpcv1.Subnet{
		PublicGateway: &vpcv1.PublicGatewayReference{ID: &id, Name: &name},
	})
	if s.PublicGatewayID != "pgw-1" {
		t.Errorf("PublicGatewayID = %q, want pgw-1", s.PublicGatewayID)
	}
	if s.PublicGatewayName != "pgw-fra" {
		t.Errorf("PublicGatewayName = %q, want pgw-fra", s.PublicGatewayName)
	}
}

func TestSubnetFromSDK_NoPublicGateway(t *testing.T) {
	s := subnetFromSDK(&vpcv1.Subnet{})
	if s.PublicGatewayID != "" || s.PublicGatewayName != "" {
		t.Errorf("expected empty PGW fields, got %q/%q", s.PublicGatewayID, s.PublicGatewayName)
	}
}

// prototypeResourceGroupID returns the resource group ID carried by a subnet
// prototype, or "" when the prototype omits it.
func prototypeResourceGroupID(t *testing.T, p *vpcv1.SubnetPrototypeSubnetByCIDR) string {
	t.Helper()
	if p.ResourceGroup == nil {
		return ""
	}
	rg, ok := p.ResourceGroup.(*vpcv1.ResourceGroupIdentityByID)
	if !ok {
		t.Fatalf("ResourceGroup is %T, want *vpcv1.ResourceGroupIdentityByID", p.ResourceGroup)
	}
	if rg.ID == nil {
		return ""
	}
	return *rg.ID
}

// A subnet prototype with no resource group makes the VPC API fall back to the
// caller identity's default resource group, which a scoped service ID has no
// permission to use ("user does not have permission to use default resource
// group"). The client's configured resource group must fill the gap, exactly as
// CreateVNI already does.
func TestBuildSubnetPrototype_FallsBackToClientResourceGroup(t *testing.T) {
	p := buildSubnetPrototype(CreateSubnetOptions{
		Name:  "rovs-cluster-net",
		VPCID: "vpc-1",
		Zone:  "eu-de-3",
		CIDR:  "172.22.194.0/26",
	}, "rg-from-client")

	if got := prototypeResourceGroupID(t, p); got != "rg-from-client" {
		t.Errorf("ResourceGroup = %q, want rg-from-client", got)
	}
}

func TestBuildSubnetPrototype_OptionOverridesClientResourceGroup(t *testing.T) {
	p := buildSubnetPrototype(CreateSubnetOptions{
		Name:            "rovs-cluster-net",
		VPCID:           "vpc-1",
		Zone:            "eu-de-3",
		CIDR:            "172.22.194.0/26",
		ResourceGroupID: "rg-from-opts",
	}, "rg-from-client")

	if got := prototypeResourceGroupID(t, p); got != "rg-from-opts" {
		t.Errorf("ResourceGroup = %q, want rg-from-opts", got)
	}
}

func TestBuildSubnetPrototype_OmitsResourceGroupWhenNeitherSet(t *testing.T) {
	p := buildSubnetPrototype(CreateSubnetOptions{
		Name:  "rovs-cluster-net",
		VPCID: "vpc-1",
		Zone:  "eu-de-3",
		CIDR:  "172.22.194.0/26",
	}, "")

	if p.ResourceGroup != nil {
		t.Errorf("ResourceGroup = %v, want nil", p.ResourceGroup)
	}
}

func TestSubnetFromSDK_CopiesCRN(t *testing.T) {
	crn := "crn:v1:subnet"
	if got := subnetFromSDK(&vpcv1.Subnet{CRN: &crn}).CRN; got != crn {
		t.Errorf("CRN = %q", got)
	}
}
