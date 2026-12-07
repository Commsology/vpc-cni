package networkgateway

import (
	"testing"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func TestActiveUplink_NoHAReturnsFlatUplinkIP(t *testing.T) {
	gw := makeTestVNG("gw", "ns")
	gw.Status.UplinkIP = "10.0.0.4"
	if got := activeUplink(gw); got != "10.0.0.4" {
		t.Errorf("want the flat uplink IP, got %q", got)
	}
}

func TestActiveUplink_HAReturnsActiveMemberIP(t *testing.T) {
	gw := makeTestVNG("gw", "ns")
	gw.Spec.HighAvailability = &v1alpha1.GatewayHA{Mode: "ActiveStandby"}
	gw.Status.UplinkIP = "10.0.0.4"
	gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{
		ActiveMember: 1,
		Members: []v1alpha1.HAMember{
			{Index: 0, UplinkIP: "10.0.0.4"},
			{Index: 1, UplinkIP: "10.0.0.5"},
		},
	}
	if got := activeUplink(gw); got != "10.0.0.5" {
		t.Errorf("want member 1's uplink IP, got %q", got)
	}
}

func TestActiveUplink_HANotYetSetFallsBackToFlat(t *testing.T) {
	gw := makeTestVNG("gw", "ns")
	gw.Spec.HighAvailability = &v1alpha1.GatewayHA{Mode: "ActiveStandby"}
	gw.Status.UplinkIP = "10.0.0.4"
	if got := activeUplink(gw); got != "10.0.0.4" {
		t.Errorf("want the flat uplink IP before HA status exists, got %q", got)
	}
}

func TestActiveUplink_ActiveMemberWithoutIPFallsBackToFlat(t *testing.T) {
	gw := makeTestVNG("gw", "ns")
	gw.Spec.HighAvailability = &v1alpha1.GatewayHA{Mode: "ActiveStandby"}
	gw.Status.UplinkIP = "10.0.0.4"
	gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{ActiveMember: 1, Members: []v1alpha1.HAMember{{Index: 0, UplinkIP: "10.0.0.4"}}}
	if got := activeUplink(gw); got != "10.0.0.4" {
		t.Errorf("want the flat uplink IP when the active member has no entry, got %q", got)
	}
}
