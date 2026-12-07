package main

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

func TestLoadPlan_BuildsThePlanFromThePolicies(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = v1alpha1.AddToScheme(scheme)

	vm := v1alpha1.VPCVirtualMachine{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "db1", Labels: map[string]string{"tier": "db"}}}
	vm.Status.VirtualMachineName = "db1"
	vm.Spec.Networks = []v1alpha1.VPCVMNetwork{{Name: "n0", CUDNRef: "vlan250"}}
	vm.Status.Networks = []v1alpha1.VPCVMNetworkStatus{{Name: "n0", IP: "10.0.0.9"}}
	grp := v1alpha1.WorkloadGroup{ObjectMeta: metav1.ObjectMeta{Name: "db"}}
	grp.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "db"}}
	def := v1alpha1.FirewallPolicy{ObjectMeta: metav1.ObjectMeta{Name: "default-deny"},
		Spec: v1alpha1.FirewallPolicySpec{Category: v1alpha1.FWCategoryDefault, AppliedTo: []string{"db"}, DefaultAction: "deny", Acknowledge: true}}

	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(&vm, &grp, &def).Build()
	plan, err := loadPlan(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	_, governed, rule := firewall.Decide(plan, "a", "db1", "vlan250", "10.0.0.5", "TCP", 22, "in")
	if !governed || rule != "default deny" {
		t.Errorf("governed=%v rule=%q, want the default deny to govern db1", governed, rule)
	}
}

func TestPlanLoader_KeepsTheLastGoodPlanWhenAReadFails(t *testing.T) {
	good := firewall.Plan{Hold: true}
	calls := 0
	p := newPlanLoader(func(context.Context) (firewall.Plan, error) {
		calls++
		if calls == 1 {
			return good, nil
		}
		return firewall.Plan{}, context.DeadlineExceeded
	})
	if _, ok := p.get(); ok {
		t.Fatal("no plan before the first load")
	}
	p.refresh(context.Background())
	p.refresh(context.Background())
	got, ok := p.get()
	if !ok || !got.Hold {
		t.Errorf("plan = %+v ok = %v, want the first plan kept", got, ok)
	}
	if p.lastErr() == "" {
		t.Error("the failed read should be remembered for the status")
	}
}
