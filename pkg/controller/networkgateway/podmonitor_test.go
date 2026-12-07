package networkgateway

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func pmGateway(metrics bool) *v1alpha1.VPCNetworkGateway {
	gw := makeVNG("gw1", "team-a", nil)
	gw.UID = "uid-1"
	if metrics {
		gw.Spec.Metrics = &v1alpha1.MetricsSpec{Enabled: true}
	}
	return gw
}

func getPM(t *testing.T, c client.Client, ns, name string) (*unstructured.Unstructured, bool) {
	t.Helper()
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(podMonitorGVK)
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: ns, Name: name}, u); err != nil {
		return nil, false
	}
	return u, true
}

func TestEnsurePodMonitor_CreatesOwnedMonitorInTheGatewayNamespace(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).Build()
	r := &Reconciler{Client: c, PodMonitorInterval: "30s"}
	gw := pmGateway(true)
	if err := r.ensurePodMonitor(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	pm, ok := getPM(t, c, "team-a", podMonitorName(gw))
	if !ok {
		t.Fatal("no PodMonitor in the gateway's namespace")
	}
	owners := pm.GetOwnerReferences()
	if len(owners) != 1 || owners[0].Kind != "VPCNetworkGateway" || owners[0].Name != "gw1" || owners[0].UID != "uid-1" {
		t.Errorf("owner refs %+v", owners)
	}
	sel, _, _ := unstructured.NestedStringMap(pm.Object, "spec", "selector", "matchLabels")
	if sel["vpc.rovs.ibm.com/managed-by"] != "networkgateway" || sel["app"] != "vng-gw1" || len(sel) != 2 {
		t.Errorf("selector %v (it must pick this gateway's pods only)", sel)
	}
	if _, found, _ := unstructured.NestedMap(pm.Object, "spec", "namespaceSelector"); found {
		t.Errorf("user workload monitoring scrapes only the PodMonitor's own namespace; no namespaceSelector")
	}
	eps, _, _ := unstructured.NestedSlice(pm.Object, "spec", "podMetricsEndpoints")
	ep := eps[0].(map[string]any)
	if ep["port"] != "metrics" || ep["interval"] != "30s" {
		t.Errorf("endpoint %v", ep)
	}
}

func TestEnsurePodMonitor_IntervalChangeIsApplied(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).Build()
	gw := pmGateway(true)
	_ = (&Reconciler{Client: c, PodMonitorInterval: "30s"}).ensurePodMonitor(context.Background(), gw)
	if err := (&Reconciler{Client: c, PodMonitorInterval: "1m"}).ensurePodMonitor(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	pm, _ := getPM(t, c, "team-a", podMonitorName(gw))
	eps, _, _ := unstructured.NestedSlice(pm.Object, "spec", "podMetricsEndpoints")
	if eps[0].(map[string]any)["interval"] != "1m" {
		t.Errorf("endpoint %v", eps[0])
	}
}

func TestEnsurePodMonitor_NoneWhenOffOrGatewayHasNoMetrics(t *testing.T) {
	for name, tc := range map[string]struct {
		interval string
		metrics  bool
	}{"chart off": {"", true}, "gateway without metrics": {"30s", false}} {
		c := fake.NewClientBuilder().WithScheme(newTestScheme()).Build()
		gw := pmGateway(tc.metrics)
		if err := (&Reconciler{Client: c, PodMonitorInterval: tc.interval}).ensurePodMonitor(context.Background(), gw); err != nil {
			t.Fatal(err)
		}
		if _, ok := getPM(t, c, "team-a", podMonitorName(gw)); ok {
			t.Errorf("%s: a PodMonitor was made", name)
		}
	}
}

func TestEnsurePodMonitor_RemovedWhenMetricsTurnedOff(t *testing.T) {
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).Build()
	r := &Reconciler{Client: c, PodMonitorInterval: "30s"}
	gw := pmGateway(true)
	_ = r.ensurePodMonitor(context.Background(), gw)
	gw.Spec.Metrics.Enabled = false
	if err := r.ensurePodMonitor(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if _, ok := getPM(t, c, "team-a", podMonitorName(gw)); ok {
		t.Errorf("PodMonitor left after metrics were turned off")
	}
}

func TestEnsurePodMonitor_NeverTakesOverOrDeletesAForeignMonitor(t *testing.T) {
	foreign := &unstructured.Unstructured{}
	foreign.SetGroupVersionKind(podMonitorGVK)
	gw := pmGateway(true)
	foreign.SetNamespace("team-a")
	foreign.SetName(podMonitorName(gw))
	foreign.Object["spec"] = map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "mine"}}}
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(foreign).Build()
	r := &Reconciler{Client: c, PodMonitorInterval: "30s"}
	if err := r.ensurePodMonitor(context.Background(), gw); err == nil {
		t.Errorf("expected an error: the name is taken by a monitor the gateway does not own")
	}
	gw.Spec.Metrics.Enabled = false
	_ = r.ensurePodMonitor(context.Background(), gw)
	if _, ok := getPM(t, c, "team-a", podMonitorName(gw)); !ok {
		t.Errorf("a foreign PodMonitor was deleted")
	}
}
