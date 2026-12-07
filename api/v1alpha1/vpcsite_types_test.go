package v1alpha1

import (
	"encoding/json"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestVPCSiteTypes_RoundTripAndDeepCopy(t *testing.T) {
	now := metav1.NewTime(time.Now().UTC().Truncate(time.Second))
	site := &VPCSite{
		ObjectMeta: metav1.ObjectMeta{Name: "dr", Annotations: map[string]string{ForceActivateAnnotation: "2"}},
		Spec: VPCSiteSpec{
			Name: "dr", State: "Active", Epoch: 2, StandbyMode: "Warm",
			Link: &SiteLink{TransitGatewayID: "gw", ConnectionID: "c-dr", PeerConnectionID: "c-prod", SharedPrefixes: []string{"10.254.10.0/24"}},
		},
		Status: VPCSiteStatus{
			Phase: "Activating", State: "Standby", Epoch: 1,
			Link: SiteLinkStatus{
				Healthy: true, DeniedOwn: []string{"10.254.10.0/24"}, DeniedPeer: []string{"10.254.10.0/24"},
				PeerDeniedAt: &now, PeerDeniedEpoch: 2, Report: &PendingReport{ID: "r1", RequestedAt: now},
			},
			LastActivation: &SiteActivation{Epoch: 1, Time: now, Seconds: 150},
			Readiness:      []string{"waiting for a route report"},
		},
	}
	raw, err := json.Marshal(site)
	if err != nil {
		t.Fatal(err)
	}
	var back VPCSite
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if !equality.Semantic.DeepEqual(site.Spec, back.Spec) || !equality.Semantic.DeepEqual(site.Status, back.Status) {
		t.Errorf("round trip changed the object:\n%+v\n%+v", site, back)
	}
	cp := site.DeepCopy()
	cp.Spec.Link.SharedPrefixes[0] = "changed"
	cp.Status.Link.DeniedOwn[0] = "changed"
	cp.Status.Link.Report.ID = "changed"
	if site.Spec.Link.SharedPrefixes[0] != "10.254.10.0/24" || site.Status.Link.DeniedOwn[0] != "10.254.10.0/24" || site.Status.Link.Report.ID != "r1" {
		t.Error("deep copy shares memory with the original")
	}
}

func TestVPCSiteCRD_RejectsBadSpecs(t *testing.T) {
	crd := loadCRD(t, "vpc.rovs.ibm.com_vpcsites.yaml")
	if got := dig(t, crd, "spec", "scope"); got != "Cluster" {
		t.Errorf("scope = %v, want Cluster", got)
	}
	spec := dig(t, schemaRoot(t, crd), "properties", "spec")
	if got := enumOf(t, spec, "properties", "state"); !sameSet(got, []string{"Active", "Standby"}) {
		t.Errorf("state enum = %v", got)
	}
	if got := enumOf(t, spec, "properties", "standbyMode"); !sameSet(got, []string{"Warm", "PilotLight"}) {
		t.Errorf("standbyMode enum = %v", got)
	}
	if got := dig(t, spec, "properties", "standbyMode", "default"); got != "Warm" {
		t.Errorf("standbyMode default = %v", got)
	}
	prefixes := dig(t, spec, "properties", "link", "properties", "sharedPrefixes")
	if dig(t, prefixes, "minItems") != int64(1) && dig(t, prefixes, "minItems") != float64(1) {
		t.Errorf("sharedPrefixes minItems = %v", dig(t, prefixes, "minItems"))
	}
	if dig(t, prefixes, "maxItems") != int64(10) && dig(t, prefixes, "maxItems") != float64(10) {
		t.Errorf("sharedPrefixes maxItems = %v", dig(t, prefixes, "maxItems"))
	}
	if dig(t, prefixes, "items", "pattern") == nil {
		t.Error("sharedPrefixes items have no CIDR pattern")
	}
	found := false
	for _, r := range dig(t, spec, "properties", "link", "x-kubernetes-validations").([]interface{}) {
		if dig(t, r, "rule") == "self.connectionID != self.peerConnectionID" {
			found = true
		}
	}
	if !found {
		t.Error("link has no rule that the two connections differ")
	}
}
