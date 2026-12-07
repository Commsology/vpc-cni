package networkgateway

import (
	"context"
	"testing"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func haGateway() *v1alpha1.VPCNetworkGateway {
	gw := makeTestVNG("gw", "ns")
	gw.Spec.HighAvailability = &v1alpha1.GatewayHA{Mode: "ActiveStandby"}
	return gw
}

func TestMemberPodName_Member0KeepsTodaysNameMember1HasItsOwnPrefix(t *testing.T) {
	gw := makeTestVNG("gw", "ns")
	if got := memberPodName(gw, 0); got != vngPodName(gw) {
		t.Errorf("member 0 must keep the pod name %q, got %q", vngPodName(gw), got)
	}
	if got := memberPodName(gw, 1); got != "vngb-gw" {
		t.Errorf("member 1 = %q, want vngb-gw: no gateway's pod starts vngb-", got)
	}
}

func TestMemberCount_OneWithoutHAAndTwoWith(t *testing.T) {
	if n := memberCount(makeTestVNG("gw", "ns")); n != 1 {
		t.Errorf("no HA: %d members, want 1", n)
	}
	if n := memberCount(haGateway()); n != 2 {
		t.Errorf("HA: %d members, want 2", n)
	}
}

func TestMemberContext_DefaultsToMemberZero(t *testing.T) {
	if got := memberOf(context.Background()); got != 0 {
		t.Errorf("default member = %d, want 0", got)
	}
	if got := memberOf(withMember(context.Background(), 1)); got != 1 {
		t.Errorf("member from context = %d, want 1", got)
	}
}

func TestStoreAndLoadMember_RoundTripTheFlatUplinkFields(t *testing.T) {
	gw := haGateway()
	ensureMembers(gw)
	gw.Status.UplinkVNIID, gw.Status.UplinkIP, gw.Status.UplinkMAC = "vni-1", "10.0.0.5", "fa:16:3e:00:00:01"
	gw.Status.UplinkAttached, gw.Status.UplinkAttachmentID, gw.Status.UplinkBMServerID, gw.Status.UplinkWorkerID = true, "att-1", "bm-1", "node-b"
	storeMember(gw, 1)

	gw.Status.UplinkVNIID, gw.Status.UplinkIP, gw.Status.UplinkMAC = "", "", ""
	gw.Status.UplinkAttached, gw.Status.UplinkAttachmentID, gw.Status.UplinkBMServerID, gw.Status.UplinkWorkerID = false, "", "", ""
	loadMember(gw, 1)

	if gw.Status.UplinkVNIID != "vni-1" || gw.Status.UplinkIP != "10.0.0.5" || gw.Status.UplinkMAC != "fa:16:3e:00:00:01" ||
		!gw.Status.UplinkAttached || gw.Status.UplinkAttachmentID != "att-1" || gw.Status.UplinkBMServerID != "bm-1" || gw.Status.UplinkWorkerID != "node-b" {
		t.Errorf("flat fields did not round-trip: %+v", gw.Status)
	}
}

func TestMirrorActive_FlatFieldsDescribeTheActiveMember(t *testing.T) {
	gw := haGateway()
	ensureMembers(gw)
	gw.Status.HighAvailability.ActiveMember = 1
	gw.Status.HighAvailability.Members[0] = v1alpha1.HAMember{Index: 0, Role: "Standby", UplinkVNIID: "vni-0", UplinkIP: "10.0.0.4", PodName: "vng-gw", PodIP: "172.1.0.4", Ready: true}
	gw.Status.HighAvailability.Members[1] = v1alpha1.HAMember{Index: 1, Role: "Active", UplinkVNIID: "vni-1", UplinkIP: "10.0.0.5", PodName: "vngb-gw", PodIP: "172.1.0.5", Ready: true}
	mirrorActive(gw)
	s := gw.Status
	if s.UplinkVNIID != "vni-1" || s.UplinkIP != "10.0.0.5" || s.PodName != "vngb-gw" || s.PodIP != "172.1.0.5" || !s.PodReady {
		t.Errorf("flat fields must describe member 1: %+v", s)
	}
}

func TestEnsureMembers_AdoptsARunningSinglePodAsMember0(t *testing.T) {
	gw := haGateway()
	gw.Status.UplinkVNIID, gw.Status.UplinkIP, gw.Status.PodName = "vni-0", "10.0.0.4", "vng-gw"
	ensureMembers(gw)
	ha := gw.Status.HighAvailability
	if ha == nil || len(ha.Members) != 2 {
		t.Fatalf("want two members, got %+v", ha)
	}
	if ha.Members[0].UplinkVNIID != "vni-0" || ha.Members[0].UplinkIP != "10.0.0.4" {
		t.Errorf("a running single pod becomes member 0 with its VNI, got %+v", ha.Members[0])
	}
	if ha.ActiveMember != 0 {
		t.Errorf("the running pod stays active, got active member %d", ha.ActiveMember)
	}
}

func TestEnsureMembers_NewGatewayStartsWithThePreferredMemberActive(t *testing.T) {
	gw := haGateway()
	gw.Spec.HighAvailability.PreferredMember = 1
	ensureMembers(gw)
	if got := gw.Status.HighAvailability.ActiveMember; got != 1 {
		t.Errorf("active member = %d, want the preferred member 1", got)
	}
	if gw.Status.HighAvailability.Members[1].Role != "Active" || gw.Status.HighAvailability.Members[0].Role != "Standby" {
		t.Errorf("roles = %+v", gw.Status.HighAvailability.Members)
	}
}

func TestBuildMemberPod_NoHAIsTodaysPod(t *testing.T) {
	gw := makeTestVNG("gw", "ns")
	pod := buildMemberPod(gw, testRouterImage, "c", "", 0, "active")
	if pod.Name != "vng-gw" {
		t.Errorf("name = %q", pod.Name)
	}
	if _, has := pod.Labels["vpc.rovs.ibm.com/ha-role"]; has {
		t.Error("a single-pod gateway carries no ha-role label")
	}
	if pod.Spec.Affinity != nil {
		t.Error("a single-pod gateway has no anti-affinity")
	}
}

func TestBuildMemberPod_Member1IsAStandbyOnAnotherWorker(t *testing.T) {
	gw := haGateway()
	pod := buildMemberPod(gw, testRouterImage, "c", "", 1, "standby")
	if pod.Name != "vngb-gw" {
		t.Errorf("name = %q", pod.Name)
	}
	if pod.Labels["vpc.rovs.ibm.com/ha-role"] != "standby" {
		t.Errorf("ha-role label = %q", pod.Labels["vpc.rovs.ibm.com/ha-role"])
	}
	terms := pod.Spec.Affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution
	if len(terms) != 1 || terms[0].TopologyKey != "kubernetes.io/hostname" || terms[0].LabelSelector.MatchLabels["app"] != "vng-gw" {
		t.Errorf("members must never share a worker, got %+v", terms)
	}
	var role string
	for _, e := range pod.Spec.Containers[0].Env {
		if e.Name == "GW_ROLE" {
			role = e.Value
		}
	}
	if role != "standby" {
		t.Errorf("GW_ROLE = %q, want standby", role)
	}
}

func TestBuildMemberPod_EachMemberKeepsItsOwnLeaseClaim(t *testing.T) {
	gw := haGateway()
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true, LeasePersistence: &v1alpha1.DHCPLeasePersistence{Enabled: true}}
	claim := func(i int32) string {
		for _, v := range buildMemberPod(gw, testRouterImage, "c", "", i, "active").Spec.Volumes {
			if v.Name == "dhcp-leases" && v.PersistentVolumeClaim != nil {
				return v.PersistentVolumeClaim.ClaimName
			}
		}
		return ""
	}
	if claim(0) != "gw-dhcp-leases" || claim(1) != "gw-dhcp-leases-m1" {
		t.Errorf("claims = %q and %q", claim(0), claim(1))
	}
}

// A member's names must not be a name another gateway could have: the namespace
// editor who names a gateway "gw-1" or "gw-m1" must not capture the pod, the
// VNI or the lease claim of gateway "gw"'s standby.
func TestMemberNames_CannotCollideWithAnotherGatewaysNames(t *testing.T) {
	r := &Reconciler{ClusterID: "c"}
	ha := haGateway()
	standbyPod := memberPodName(ha, 1)
	standbyVNI := r.memberVNIName(ha, 1)
	standbyClaim := leaseClaimName(ha, 1)
	standbyAtt := memberAttachmentName("c", "ns", ha.Name, 311, 1)
	for _, other := range []string{"gw-1", "gw-m1", "gw-m", "b-gw", "gw-dhcp-leases-m1", "gw-1-dhcp-leases", "gw-b"} {
		o := makeTestVNG(other, "ns")
		if standbyPod == vngPodName(o) || standbyPod == memberPodName(o, 1) {
			t.Errorf("standby pod %q collides with gateway %q", standbyPod, other)
		}
		if standbyVNI == r.memberVNIName(o, 0) || standbyVNI == r.memberVNIName(o, 1) {
			t.Errorf("standby VNI name %q collides with gateway %q", standbyVNI, other)
		}
		if standbyClaim == leaseClaimName(o, 0) || standbyClaim == leaseClaimName(o, 1) {
			t.Errorf("standby lease claim %q collides with gateway %q", standbyClaim, other)
		}
		if standbyAtt == uplinkAttachmentName("c", "ns", other, 311) || standbyAtt == memberAttachmentName("c", "ns", other, 311, 1) {
			t.Errorf("standby attachment name %q collides with gateway %q", standbyAtt, other)
		}
	}
}
