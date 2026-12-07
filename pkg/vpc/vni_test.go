package vpc

import (
	"context"
	"strings"
	"testing"

	"github.com/IBM/vpc-go-sdk/vpcv1"
)

// normalizeSpoofing is the single authority for the VPC rule that IP spoofing
// is only valid when infrastructure NAT is enabled. CreateVNI applies it so the
// reconcilers can pass spec values through unchanged.
func TestNormalizeSpoofing(t *testing.T) {
	cases := []struct {
		name        string
		spoof, nat  bool
		want        bool
	}{
		{"both on stays on", true, true, true},
		{"spoof on, nat off normalizes off", true, false, false},
		{"spoof off, nat on stays off", false, true, false},
		{"both off stays off", false, false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeSpoofing(tc.spoof, tc.nat); got != tc.want {
				t.Errorf("normalizeSpoofing(%v, %v) = %v, want %v", tc.spoof, tc.nat, got, tc.want)
			}
		})
	}
}

func TestBuildPrimaryIPPrototype_AutoWhenEmpty(t *testing.T) {
	p := buildPrimaryIPPrototype("")
	if p.Address != nil {
		t.Fatalf("expected nil Address for auto-allocate, got %q", *p.Address)
	}
	if p.AutoDelete == nil || !*p.AutoDelete {
		t.Fatal("expected AutoDelete=true")
	}
}

func TestBuildPrimaryIPPrototype_AddressWhenRequested(t *testing.T) {
	p := buildPrimaryIPPrototype("10.240.64.5")
	if p.Address == nil || *p.Address != "10.240.64.5" {
		t.Fatalf("expected Address 10.240.64.5, got %v", p.Address)
	}
}

func TestVNIFromSDK_CopiesSecurityGroupIDs(t *testing.T) {
	a, b := "sg-a", "sg-b"
	with := vniFromSDK(&vpcv1.VirtualNetworkInterface{
		SecurityGroups: []vpcv1.SecurityGroupReference{{ID: &a}, {ID: &b}},
	})
	if got := with.SecurityGroupIDs; len(got) != 2 || got[0] != "sg-a" || got[1] != "sg-b" {
		t.Errorf("SecurityGroupIDs = %v, want [sg-a sg-b]", got)
	}

	without := vniFromSDK(&vpcv1.VirtualNetworkInterface{})
	if len(without.SecurityGroupIDs) != 0 {
		t.Errorf("SecurityGroupIDs = %v, want empty", without.SecurityGroupIDs)
	}
}

func TestVNIFromSDK_CopiesCRN(t *testing.T) {
	crn := "crn:v1:vni"
	if got := vniFromSDK(&vpcv1.VirtualNetworkInterface{CRN: &crn}).CRN; got != crn {
		t.Errorf("CRN = %q", got)
	}
}

func TestVNISecurityGroups_AttachAndDetach(t *testing.T) {
	var calls []string
	c := lbClient(t, map[string]func(map[string]any) (int, string){
		"PUT /security_groups/sg2/targets/vni1": func(map[string]any) (int, string) {
			calls = append(calls, "attach")
			return 201, `{"id":"vni1","resource_type":"virtual_network_interface","href":"h","crn":"c","name":"n"}`
		},
		"DELETE /security_groups/sg1/targets/vni1": func(map[string]any) (int, string) { calls = append(calls, "detach"); return 204, `` },
	})
	if err := c.AttachVNISecurityGroup(context.Background(), "vni1", "sg2"); err != nil {
		t.Fatal(err)
	}
	if err := c.DetachVNISecurityGroup(context.Background(), "vni1", "sg1"); err != nil {
		t.Fatal(err)
	}
	if strings.Join(calls, ",") != "attach,detach" {
		t.Errorf("calls = %v", calls)
	}
}
