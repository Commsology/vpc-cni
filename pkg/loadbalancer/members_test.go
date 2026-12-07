package loadbalancer

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func workloads() []firewall.Workload {
	web := map[string]string{"app": "web"}
	return []firewall.Workload{
		{Namespace: "a", Name: "web-2", Labels: web, Ports: []firewall.Port{{Network: "vlan322", IP: "10.250.3.5"}}},
		{Namespace: "a", Name: "web-1", Labels: web, Ports: []firewall.Port{{Network: "vlan322", IP: "10.250.3.4"}}},
		{Namespace: "b", Name: "web-other", Labels: web, Ports: []firewall.Port{{Network: "vlan322", IP: "10.250.3.9"}}},
		{Namespace: "a", Name: "web-elsewhere", Labels: web, Ports: []firewall.Port{{Network: "vlan999", IP: "10.250.4.4"}}},
		{Namespace: "a", Name: "web-pending", Labels: web, Ports: []firewall.Port{{Network: "vlan322"}}},
		{Namespace: "a", Name: "db", Labels: map[string]string{"app": "db"}, Ports: []firewall.Port{{Network: "vlan322", IP: "10.250.3.8"}}},
	}
}

func TestMembers_SameNamespaceOnlyAndNamedNetwork(t *testing.T) {
	pool := spec().Pools[0]
	pool.Algorithm = "weighted_round_robin"
	pool.Members.Static = []v1alpha1.LBStaticMember{{Address: "10.250.0.50", Port: 9090, Weight: 10}}
	got := Members(pool, "a", workloads(), map[string]bool{"web-2": true})
	want := []vpc.LBMemberSpec{
		{Address: "10.250.0.50", Port: 9090, Weight: 10},
		{Address: "10.250.3.4", Port: 8080, Weight: 50},
		{Address: "10.250.3.5", Port: 8080, Weight: 0},
	}
	if len(got) != len(want) {
		t.Fatalf("members = %+v; want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("member %d = %+v; want %+v", i, got[i], want[i])
		}
	}
}

func TestMembers_StaticDefaultsToPoolPortAndWeight(t *testing.T) {
	pool := spec().Pools[0]
	pool.Algorithm = "weighted_round_robin"
	pool.Members.Weight = 20
	pool.Members.Static = []v1alpha1.LBStaticMember{{Address: "10.250.0.50"}}
	got := Members(pool, "zzz", nil, nil)
	if len(got) != 1 || got[0] != (vpc.LBMemberSpec{Address: "10.250.0.50", Port: 8080, Weight: 20}) {
		t.Errorf("members = %+v", got)
	}
}

func TestMembers_AnotherNamespacesVMIsNeverAMember(t *testing.T) {
	for _, m := range Members(spec().Pools[0], "b", workloads(), nil) {
		if m.Address != "10.250.3.9" {
			t.Errorf("namespace b got a member from another namespace: %+v", m)
		}
	}
}

func TestMemberVMs_MapsAddressToVM(t *testing.T) {
	got := MemberVMs(spec().Pools[0], "a", workloads())
	if len(got) != 2 || got["10.250.3.4"] != "web-1" || got["10.250.3.5"] != "web-2" {
		t.Errorf("got %v", got)
	}
}

func TestMembers_UnweightedPoolHasNoWeightAndDropsDeletingVMs(t *testing.T) {
	// The VPC takes a member weight only in a weighted_round_robin pool.
	for _, alg := range []string{"", "round_robin", "least_connections"} {
		pool := spec().Pools[0]
		pool.Algorithm = alg
		got := Members(pool, "a", workloads(), map[string]bool{"web-2": true})
		if len(got) != 1 || got[0] != (vpc.LBMemberSpec{Address: "10.250.3.4", Port: 8080}) {
			t.Errorf("%q: members = %+v", alg, got)
		}
	}
}

func TestMembers_EmptySelectorSelectsNoVMs(t *testing.T) {
	pool := spec().Pools[0]
	pool.Members.Selector = metav1.LabelSelector{}
	pool.Members.Static = []v1alpha1.LBStaticMember{{Address: "10.250.0.50"}}
	got := Members(pool, "a", workloads(), nil)
	if len(got) != 1 || got[0].Address != "10.250.0.50" {
		t.Errorf("members = %+v", got)
	}
}
