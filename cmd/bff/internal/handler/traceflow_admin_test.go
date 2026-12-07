package handler

import (
	"context"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/traceflow"
)

func adminObject(kind, name string, spec map[string]interface{}) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "policy.networking.k8s.io/v1alpha1", "kind": kind,
		"metadata": map[string]interface{}{"name": name}, "spec": spec,
	}}
}

func TestTraceflow_AdminPoliciesAreReadWithTheirKind(t *testing.T) {
	dyn := newFakeDynamicClient()
	ctx := context.Background()
	if _, err := dyn.Resource(adminNetworkPolicyGVR).Create(ctx, adminObject("AdminNetworkPolicy", "no-out", map[string]interface{}{"priority": int64(10)}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := dyn.Resource(baselineAdminPolicyGVR).Create(ctx, adminObject("BaselineAdminNetworkPolicy", "default", map[string]interface{}{}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	h := &TraceflowHandler{dyn: dyn}
	pols, unreadable := h.adminPolicies(ctx)
	if unreadable || len(pols) != 2 {
		t.Fatalf("policies %+v unreadable %v", pols, unreadable)
	}
	kinds := map[string]int64{}
	for _, p := range pols {
		kinds[p.Kind] = p.Priority
	}
	if kinds[traceflow.KindAdminNetworkPolicy] != 10 {
		t.Fatalf("kinds %v", kinds)
	}
	if _, ok := kinds[traceflow.KindBaselineAdminNetworkPolicy]; !ok {
		t.Fatalf("kinds %v", kinds)
	}
}

// A policy that cannot be read could decide anything, so nothing may be said
// about the admin layer.
func TestTraceflow_AnUnreadableAdminPolicyMarksTheLayerUnreadable(t *testing.T) {
	dyn := newFakeDynamicClient()
	ctx := context.Background()
	if _, err := dyn.Resource(adminNetworkPolicyGVR).Create(ctx, adminObject("AdminNetworkPolicy", "bad", map[string]interface{}{"priority": "high"}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	_, unreadable := (&TraceflowHandler{dyn: dyn}).adminPolicies(ctx)
	if !unreadable {
		t.Fatal("expected unreadable")
	}
}
