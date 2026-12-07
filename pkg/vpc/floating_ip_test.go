package vpc

import (
	"testing"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// resourceGroupIDOf reads the ID out of any prototype's ResourceGroup field.
func resourceGroupIDOf(t *testing.T, rg vpcv1.ResourceGroupIdentityIntf) string {
	t.Helper()
	if rg == nil {
		return ""
	}
	byID, ok := rg.(*vpcv1.ResourceGroupIdentityByID)
	if !ok {
		t.Fatalf("ResourceGroup is %T, want *vpcv1.ResourceGroupIdentityByID", rg)
	}
	if byID.ID == nil {
		return ""
	}
	return *byID.ID
}

func TestBuildFloatingIPPrototype_ByTargetSetsResourceGroup(t *testing.T) {
	p := buildFloatingIPPrototype(CreateFloatingIPOptions{Name: "fip", VNIID: "vni-1"}, "rg-1")

	byTarget, ok := p.(*vpcv1.FloatingIPPrototypeFloatingIPByTarget)
	if !ok {
		t.Fatalf("prototype is %T, want ByTarget", p)
	}
	if got := resourceGroupIDOf(t, byTarget.ResourceGroup); got != "rg-1" {
		t.Errorf("ResourceGroup = %q, want rg-1", got)
	}
}

func TestBuildFloatingIPPrototype_ByZoneSetsResourceGroup(t *testing.T) {
	p := buildFloatingIPPrototype(CreateFloatingIPOptions{Name: "fip", Zone: "eu-de-3"}, "rg-1")

	byZone, ok := p.(*vpcv1.FloatingIPPrototypeFloatingIPByZone)
	if !ok {
		t.Fatalf("prototype is %T, want ByZone", p)
	}
	if got := resourceGroupIDOf(t, byZone.ResourceGroup); got != "rg-1" {
		t.Errorf("ResourceGroup = %q, want rg-1", got)
	}
}

func TestBuildFloatingIPPrototype_OmitsResourceGroupWhenUnset(t *testing.T) {
	p := buildFloatingIPPrototype(CreateFloatingIPOptions{Name: "fip", VNIID: "vni-1"}, "")

	if rg := p.(*vpcv1.FloatingIPPrototypeFloatingIPByTarget).ResourceGroup; rg != nil {
		t.Errorf("ResourceGroup = %v, want nil", rg)
	}
}

func TestFIPFromSDK_CopiesCRN(t *testing.T) {
	crn := "crn:v1:fip"
	if got := fipFromSDK(&vpcv1.FloatingIP{CRN: &crn}).CRN; got != crn {
		t.Errorf("CRN = %q", got)
	}
}
