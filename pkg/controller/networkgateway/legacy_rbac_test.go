package networkgateway

import (
	"context"
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func legacySCCBinding(namespace string) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "vng-router-scc", Namespace: namespace},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "lite-gateway-scc"},
	}
}

// The stale binding is a privilege grant, so it must go even when SCC
// management is switched off now.
func TestReconcile_NoSCCRole_RemovesStaleSCCRoleBinding(t *testing.T) {
	scheme := newTestScheme()
	vng := makeVNG("off-vng", "ns-off", nil)
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).
		WithObjects(vng, legacySCCBinding("ns-off")).WithStatusSubresource(vng).Build()
	r := &Reconciler{
		Client: fakeClient, Scheme: scheme, VPC: vpc.NewMockClient(),
		ClusterID: "cluster-abc", VPCID: "vpc-123", Zone: "eu-de-1",
	}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: types.NamespacedName{Name: "off-vng", Namespace: "ns-off"},
	}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
	err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "vng-router-scc", Namespace: "ns-off"}, &rbacv1.RoleBinding{})
	if err == nil {
		t.Error("stale vng-router-scc RoleBinding should be deleted with SCC management off")
	}
}

// A namespace whose gateway was deleted is never reconciled again, so the
// startup sweep must remove the stale binding from every namespace.
func TestSweepLegacySCCRoleBindings_DeletesInEveryNamespace(t *testing.T) {
	scheme := newTestScheme()
	other := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "someone-else", Namespace: "ns-a"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "view"},
	}
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-a"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-b"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-c"}},
		legacySCCBinding("ns-a"), legacySCCBinding("ns-b"), other,
	).Build()

	if err := SweepLegacySCCRoleBindings(context.Background(), fakeClient, fakeClient); err != nil {
		t.Fatalf("SweepLegacySCCRoleBindings() error = %v", err)
	}

	rbs := &rbacv1.RoleBindingList{}
	if err := fakeClient.List(context.Background(), rbs, client.InNamespace("")); err != nil {
		t.Fatalf("list RoleBindings: %v", err)
	}
	if len(rbs.Items) != 1 || rbs.Items[0].Name != "someone-else" {
		t.Errorf("want only the unrelated RoleBinding left, got %v", rbs.Items)
	}
}

// A failed sweep must be tried again: a namespace whose gateway is gone is
// never reconciled, so nothing else removes its stale binding.
func TestSweepLegacySCCRoleBindingsWithRetry_RetriesAfterFailure(t *testing.T) {
	scheme := newTestScheme()
	failures := 2
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-a"}},
		legacySCCBinding("ns-a"),
	).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if failures > 0 {
				failures--
				return errors.New("apiserver unavailable")
			}
			return c.List(ctx, list, opts...)
		},
	}).Build()

	backoff := wait.Backoff{Duration: time.Millisecond, Factor: 1, Steps: 5}
	if err := SweepLegacySCCRoleBindingsWithRetry(context.Background(), fakeClient, fakeClient, backoff); err != nil {
		t.Fatalf("want success after two failures, got %v", err)
	}
	err := fakeClient.Get(context.Background(), types.NamespacedName{Name: "vng-router-scc", Namespace: "ns-a"}, &rbacv1.RoleBinding{})
	if err == nil {
		t.Error("stale binding should be deleted once a retry succeeds")
	}
}

func TestSweepLegacySCCRoleBindingsWithRetry_GivesUpAfterSteps(t *testing.T) {
	scheme := newTestScheme()
	fakeClient := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return errors.New("apiserver unavailable")
		},
	}).Build()
	backoff := wait.Backoff{Duration: time.Millisecond, Factor: 1, Steps: 3}
	if err := SweepLegacySCCRoleBindingsWithRetry(context.Background(), fakeClient, fakeClient, backoff); err == nil {
		t.Error("want an error when every attempt fails")
	}
}
