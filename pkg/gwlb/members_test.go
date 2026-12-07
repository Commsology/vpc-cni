package gwlb

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

const mac1 = "02:00:00:00:00:01"

func webVVM(name, ip string) firewall.Workload {
	return firewall.Workload{Namespace: "a", Name: name, Labels: map[string]string{"app": "web"},
		Ports: []firewall.Port{{Network: "ln", Name: "nic", IP: ip}}}
}

func pool(network string) v1alpha1.LBPool {
	return v1alpha1.LBPool{Name: "web", Protocol: "tcp",
		Members: v1alpha1.LBMembers{Selector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}, Network: network, Port: 8080}}
}

func l2web(ns, vm, mac string) L2Iface {
	return L2Iface{Namespace: ns, VM: vm, Network: "l2a", MAC: mac, Labels: map[string]string{"app": "web"}}
}

func TestMembers_VPCVM(t *testing.T) {
	other := webVVM("x", "10.2.0.9")
	other.Namespace = "b"
	got := PoolMembers(lb("web", 0), pool("ln"), []firewall.Workload{webVVM("web1", "10.2.0.20"), other}, nil, nil, nil)
	want := []Member{{Name: "web1", Address: "10.2.0.20", Port: 8080}}
	if len(got) != 1 || got[0] != want[0] {
		t.Fatalf("got %+v", got)
	}
}

func TestMembers_Layer2Lease(t *testing.T) {
	leases := map[string][]Lease{"l2a": {{MAC: mac1, IP: "10.1.0.20"}}}
	got := PoolMembers(lb("web", 0), pool("l2a"), nil, []L2Iface{l2web("a", "web1", mac1)}, leases, nil)
	if len(got) != 1 || got[0] != (Member{Name: "web1", Address: "10.1.0.20", Port: 8080}) {
		t.Fatalf("got %+v", got)
	}
}

func TestMembers_DuplicateMACNotTrusted(t *testing.T) {
	leases := map[string][]Lease{"l2a": {{MAC: mac1, IP: "10.1.0.20"}}}
	l2 := []L2Iface{l2web("a", "web1", mac1), l2web("b", "thief", mac1)}
	if got := PoolMembers(lb("web", 0), pool("l2a"), nil, l2, leases, nil); len(got) != 0 {
		t.Fatalf("a MAC on two VMs must not be trusted, got %+v", got)
	}
}

func TestMembers_TwoLeasesForOneMACNotTrusted(t *testing.T) {
	leases := map[string][]Lease{"l2a": {{MAC: mac1, IP: "10.1.0.20"}, {MAC: "02:00:00:00:00:01", IP: "10.1.0.99"}}}
	if got := PoolMembers(lb("web", 0), pool("l2a"), nil, []L2Iface{l2web("a", "web1", mac1)}, leases, nil); len(got) != 0 {
		t.Fatalf("a MAC with two leases must not be trusted, got %+v", got)
	}
}

func TestMembers_NoLease(t *testing.T) {
	if got := PoolMembers(lb("web", 0), pool("l2a"), nil, []L2Iface{l2web("a", "web1", mac1)}, nil, nil); len(got) != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestMembers_DeletingDrains(t *testing.T) {
	ws := []firewall.Workload{webVVM("web1", "10.2.0.20")}
	p := pool("ln")
	p.Algorithm = "weighted_round_robin"
	got := PoolMembers(lb("web", 0), p, ws, nil, nil, map[string]bool{"web1": true})
	if len(got) != 1 || got[0].Weight != 0 {
		t.Fatalf("weighted: %+v", got)
	}
	if got := PoolMembers(lb("web", 0), pool("ln"), ws, nil, nil, map[string]bool{"web1": true}); len(got) != 0 {
		t.Fatalf("round robin: %+v", got)
	}
}

func TestMembers_StaticNamed(t *testing.T) {
	p := pool("ln")
	p.Members.Static = []v1alpha1.LBStaticMember{{Address: "10.2.0.50"}, {Address: "10.2.0.51", Port: 9000}}
	got := PoolMembers(lb("web", 0), p, nil, nil, nil, nil)
	if len(got) != 2 || got[0] != (Member{Name: "static_0", Address: "10.2.0.50", Port: 8080}) || got[1] != (Member{Name: "static_1", Address: "10.2.0.51", Port: 9000}) {
		t.Fatalf("got %+v", got)
	}
}

func TestMembers_Backup(t *testing.T) {
	l := lb("web", 0)
	main := pool("ln")
	main.BackupPool = "spare"
	spare := pool("ln")
	spare.Name = "spare"
	spare.Members.Selector = metav1.LabelSelector{MatchLabels: map[string]string{"app": "spare"}}
	l.Spec.Pools = []v1alpha1.LBPool{main, spare}
	s := webVVM("s1", "10.2.0.30")
	s.Labels = map[string]string{"app": "spare"}
	got := PoolMembers(l, main, []firewall.Workload{webVVM("web1", "10.2.0.20"), s}, nil, nil, nil)
	if len(got) != 2 || got[1] != (Member{Name: "s1", Address: "10.2.0.30", Port: 8080, Backup: true}) {
		t.Fatalf("got %+v", got)
	}
}

func vmi(ns, name, phase, iface, nad, mac string) unstructured.Unstructured {
	return unstructured.Unstructured{Object: map[string]interface{}{
		"metadata": map[string]interface{}{"namespace": ns, "name": name},
		"spec": map[string]interface{}{"networks": []interface{}{
			map[string]interface{}{"name": "default", "pod": map[string]interface{}{}},
			map[string]interface{}{"name": iface, "multus": map[string]interface{}{"networkName": nad}},
		}},
		"status": map[string]interface{}{"phase": phase, "interfaces": []interface{}{
			map[string]interface{}{"name": iface, "mac": mac},
		}},
	}}
}

func TestL2Interfaces(t *testing.T) {
	vm := unstructured.Unstructured{Object: map[string]interface{}{
		"metadata": map[string]interface{}{"namespace": "a", "name": "web1", "labels": map[string]interface{}{"app": "web"}},
	}}
	nads := map[string]string{"a/l2a-nad": "l2a"}
	got := L2Interfaces([]unstructured.Unstructured{vm}, []unstructured.Unstructured{
		vmi("a", "web1", "Running", "nic1", "l2a-nad", mac1),
		vmi("a", "off", "Scheduling", "nic1", "l2a-nad", "02:00:00:00:00:02"),
		vmi("a", "other", "Running", "nic1", "a/unknown", "02:00:00:00:00:03"),
	}, nads)
	want := L2Iface{Namespace: "a", VM: "web1", Network: "l2a", MAC: mac1, Labels: map[string]string{"app": "web"}}
	if len(got) != 1 || got[0].VM != want.VM || got[0].Network != want.Network || got[0].MAC != want.MAC || got[0].Labels["app"] != "web" {
		t.Fatalf("got %+v", got)
	}
}

// HAProxy refuses two servers of one name in a backend, which would freeze the
// router's config: a VM in both a pool and its backup pool is a member once.
func TestMembers_BackupSkipsPrimaryMembers(t *testing.T) {
	l := lb("web", 0)
	main := pool("ln")
	main.BackupPool = "spare"
	spare := pool("ln")
	spare.Name = "spare"
	l.Spec.Pools = []v1alpha1.LBPool{main, spare}
	got := PoolMembers(l, main, []firewall.Workload{webVVM("web1", "10.2.0.20")}, nil, nil, nil)
	if len(got) != 1 || got[0].Backup {
		t.Fatalf("got %+v", got)
	}
}
