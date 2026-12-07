package networkgateway

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func gwWithHA(ha *v1alpha1.GatewayHA) *v1alpha1.VPCNetworkGateway {
	gw := makeTestVNG("gw", "ns")
	gw.Spec.HighAvailability = ha
	return gw
}

func TestValidate_HARejectsActiveActive(t *testing.T) {
	err := validateGateway(gwWithHA(&v1alpha1.GatewayHA{Mode: "ActiveActive"}))
	if err == nil || !strings.Contains(err.Error(), "spec.highAvailability.mode") {
		t.Fatalf("want an error naming spec.highAvailability.mode, got %v", err)
	}
}

func TestValidate_HARejectsBadPreferredMember(t *testing.T) {
	err := validateGateway(gwWithHA(&v1alpha1.GatewayHA{Mode: "ActiveStandby", PreferredMember: 2}))
	if err == nil || !strings.Contains(err.Error(), "spec.highAvailability.preferredMember") {
		t.Fatalf("want an error naming spec.highAvailability.preferredMember, got %v", err)
	}
}

func TestValidate_HAFailbackMustBeManualOrAuto(t *testing.T) {
	err := validateGateway(gwWithHA(&v1alpha1.GatewayHA{Mode: "ActiveStandby", Failback: "Sometimes"}))
	if err == nil || !strings.Contains(err.Error(), "spec.highAvailability.failback") {
		t.Fatalf("want an error naming spec.highAvailability.failback, got %v", err)
	}
}

func TestValidate_HARejectsTimingBelowFloor(t *testing.T) {
	for name, tm := range map[string]*v1alpha1.HATiming{
		"interval": {HeartbeatInterval: metav1.Duration{Duration: 100 * time.Millisecond}},
		"misses":   {FailureThreshold: 1},
	} {
		err := validateGateway(gwWithHA(&v1alpha1.GatewayHA{Mode: "ActiveStandby", Timing: tm}))
		if err == nil || !strings.Contains(err.Error(), "spec.highAvailability.timing") {
			t.Errorf("%s: want an error naming spec.highAvailability.timing, got %v", name, err)
		}
	}
}

func TestValidate_HADefaultsAreAccepted(t *testing.T) {
	for _, ha := range []*v1alpha1.GatewayHA{
		nil,
		{Mode: "ActiveStandby"},
		{Mode: "ActiveStandby", Failback: "Auto", PreferredMember: 1,
			Timing: &v1alpha1.HATiming{HeartbeatInterval: metav1.Duration{Duration: time.Second}, FailureThreshold: 3}},
	} {
		if err := validateGateway(gwWithHA(ha)); err != nil {
			t.Errorf("%+v: want no error, got %v", ha, err)
		}
	}
}
