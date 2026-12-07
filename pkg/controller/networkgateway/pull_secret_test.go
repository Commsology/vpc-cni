package networkgateway

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func routerSA(namespace string, created time.Time, pullSecrets ...string) *corev1.ServiceAccount {
	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{
		Name: "vng-router", Namespace: namespace, CreationTimestamp: metav1.NewTime(created),
	}}
	for _, s := range pullSecrets {
		sa.ImagePullSecrets = append(sa.ImagePullSecrets, corev1.LocalObjectReference{Name: s})
	}
	return sa
}

func sccReconciler(c client.Client) *Reconciler {
	return &Reconciler{
		Client: c, APIReader: c, Scheme: newTestScheme(), VPC: vpc.NewMockClient(),
		ClusterID: "cluster-abc", VPCID: "vpc-123", Zone: "eu-de-1",
		SCCClusterRole: "lite-gateway-scc",
	}
}

func reconcileOnce(t *testing.T, r *Reconciler, name, namespace string) {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: name, Namespace: namespace},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
}

// OpenShift adds the internal-registry pull secret to a new ServiceAccount a
// moment after it is created, and a pod admitted before that never gets it.
func TestReconcile_WaitsForNewRouterSAPullSecret(t *testing.T) {
	vng := makeVNG("gw", "ns-new", nil)
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).
		WithObjects(vng, routerSA("ns-new", time.Now())).WithStatusSubresource(vng).Build()
	reconcileOnce(t, sccReconciler(c), "gw", "ns-new")

	if err := c.Get(context.Background(), types.NamespacedName{Name: "vng-gw", Namespace: "ns-new"}, &corev1.Pod{}); err == nil {
		t.Error("pod must not be created before the new ServiceAccount has its pull secret")
	}
}

// A cluster without the internal registry never adds a pull secret, so the
// wait is bounded.
func TestReconcile_CreatesPodWhenOldRouterSAHasNoPullSecret(t *testing.T) {
	vng := makeVNG("gw", "ns-old", nil)
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).
		WithObjects(vng, routerSA("ns-old", time.Now().Add(-2*time.Minute))).WithStatusSubresource(vng).Build()
	reconcileOnce(t, sccReconciler(c), "gw", "ns-old")

	if err := c.Get(context.Background(), types.NamespacedName{Name: "vng-gw", Namespace: "ns-old"}, &corev1.Pod{}); err != nil {
		t.Errorf("expected pod once the wait has expired: %v", err)
	}
}

// A pod admitted before the pull secret existed cannot pull the router image
// and never recovers, so it is replaced.
func TestReconcile_RecreatesRouterPodMissingPullSecret(t *testing.T) {
	vng := makeVNG("gw", "ns-heal", nil)
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).
		WithObjects(vng, routerSA("ns-heal", time.Now().Add(-time.Hour), "vng-router-dockercfg-x")).
		WithStatusSubresource(vng).Build()
	r := sccReconciler(c)
	pod := r.buildDesiredPod(vng, "")
	if err := c.Create(context.Background(), pod); err != nil {
		t.Fatalf("create pod: %v", err)
	}
	reconcileOnce(t, r, "gw", "ns-heal")

	if err := c.Get(context.Background(), types.NamespacedName{Name: "vng-gw", Namespace: "ns-heal"}, &corev1.Pod{}); err == nil {
		t.Error("router pod without the ServiceAccount's pull secret should be deleted for recreation")
	}
}

func TestReconcile_KeepsRouterPodWithPullSecret(t *testing.T) {
	vng := makeVNG("gw", "ns-keep", nil)
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).
		WithObjects(vng, routerSA("ns-keep", time.Now().Add(-time.Hour), "vng-router-dockercfg-x")).
		WithStatusSubresource(vng).Build()
	r := sccReconciler(c)
	pod := r.buildDesiredPod(vng, "")
	pod.Spec.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "vng-router-dockercfg-x"}}
	if err := c.Create(context.Background(), pod); err != nil {
		t.Fatalf("create pod: %v", err)
	}
	reconcileOnce(t, r, "gw", "ns-keep")

	if err := c.Get(context.Background(), types.NamespacedName{Name: "vng-gw", Namespace: "ns-keep"}, &corev1.Pod{}); err != nil {
		t.Errorf("router pod with its pull secret must be kept: %v", err)
	}
}

// A pod of the same name that the gateway does not control is left alone:
// the operator must not delete or take over another team's pod.
func TestReconcile_SinglePodGatewayLeavesAForeignPodAlone(t *testing.T) {
	vng := makeVNG("gw", "ns-foreign", nil)
	foreign := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "vng-gw", Namespace: "ns-foreign", Labels: map[string]string{"owner": "someone-else"}},
		Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "x", Image: "other"}}},
	}
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).
		WithObjects(vng, foreign, routerSA("ns-foreign", time.Now().Add(-time.Hour), "pull")).WithStatusSubresource(vng).Build()
	r := sccReconciler(c)

	_, _ = r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "gw", Namespace: "ns-foreign"}})

	got := &corev1.Pod{}
	if err := c.Get(context.Background(), types.NamespacedName{Name: "vng-gw", Namespace: "ns-foreign"}, got); err != nil {
		t.Fatalf("the foreign pod must not be deleted: %v", err)
	}
	if got.Labels["owner"] != "someone-else" || got.Spec.Containers[0].Image != "other" {
		t.Errorf("the foreign pod must not be changed: %+v", got.Spec)
	}
}
