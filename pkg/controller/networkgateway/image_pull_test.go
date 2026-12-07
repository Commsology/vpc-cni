package networkgateway

import (
	"context"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const releaseNS = "rovs-vpc-cni-lite"

func pullReconciler(c client.Client, sccRole, pullNS string) *Reconciler {
	return &Reconciler{
		Client: c, APIReader: c, Scheme: newTestScheme(), VPC: vpc.NewMockClient(),
		ClusterID: "cluster-abc", VPCID: "vpc-123", Zone: "eu-de-1",
		SCCClusterRole: sccRole, ImagePullNamespace: pullNS,
	}
}

func pullBinding(t *testing.T, c client.Client, gwNamespace string) (*rbacv1.RoleBinding, bool) {
	t.Helper()
	rb := &rbacv1.RoleBinding{}
	err := c.Get(context.Background(), types.NamespacedName{Name: "vng-router-pull-" + gwNamespace, Namespace: releaseNS}, rb)
	return rb, err == nil
}

// Router pods pull their image from the release namespace. The operator grants
// that to the one account the router runs as, in the gateway's namespace, and
// to no other account.
func TestReconcile_GrantsImagePullToTheRouterAccountOnly(t *testing.T) {
	vng := makeVNG("pull-vng", "team-a", nil)
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(vng).WithStatusSubresource(vng).Build()
	reconcileOnce(t, pullReconciler(c, "lite-gateway-scc", releaseNS), "pull-vng", "team-a")

	rb, ok := pullBinding(t, c, "team-a")
	if !ok {
		t.Fatal("no image-pull RoleBinding in the release namespace")
	}
	if rb.RoleRef.Kind != "ClusterRole" || rb.RoleRef.Name != "system:image-puller" {
		t.Errorf("roleRef = %+v, want ClusterRole system:image-puller", rb.RoleRef)
	}
	want := []rbacv1.Subject{{Kind: "ServiceAccount", Name: "vng-router", Namespace: "team-a"}}
	if len(rb.Subjects) != 1 || rb.Subjects[0] != want[0] {
		t.Errorf("subjects = %+v, want %+v", rb.Subjects, want)
	}
}

// Without SCC management the router pod runs as the namespace's default account.
func TestReconcile_WithoutSCCGrantsImagePullToTheDefaultAccount(t *testing.T) {
	vng := makeVNG("pull-vng", "team-a", nil)
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(vng).WithStatusSubresource(vng).Build()
	reconcileOnce(t, pullReconciler(c, "", releaseNS), "pull-vng", "team-a")

	rb, ok := pullBinding(t, c, "team-a")
	if !ok || len(rb.Subjects) != 1 || rb.Subjects[0].Name != "default" || rb.Subjects[0].Namespace != "team-a" {
		t.Fatalf("binding = %+v (found %v), want the default account of team-a", rb, ok)
	}
}

func TestReconcile_NoImagePullGrantWhenSwitchedOff(t *testing.T) {
	vng := makeVNG("pull-vng", "team-a", nil)
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(vng).WithStatusSubresource(vng).Build()
	reconcileOnce(t, pullReconciler(c, "lite-gateway-scc", ""), "pull-vng", "team-a")

	if _, ok := pullBinding(t, c, "team-a"); ok {
		t.Fatal("an image-pull RoleBinding was made with the feature off")
	}
}

func deletingVNG(name, ns string) *v1alpha1.VPCNetworkGateway {
	now := metav1.Now()
	vng := makeVNG(name, ns, nil)
	vng.Finalizers = []string{"vpc.rovs.ibm.com/networkgateway-cleanup"}
	vng.DeletionTimestamp = &now
	return vng
}

func existingPullBinding(ns string) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "vng-router-pull-" + ns, Namespace: releaseNS},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "system:image-puller"},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: "vng-router", Namespace: ns}},
	}
}

func TestReconcileDelete_RemovesTheGrantWithTheLastGatewayOfANamespace(t *testing.T) {
	vng := deletingVNG("pull-vng", "team-a")
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(vng, existingPullBinding("team-a")).WithStatusSubresource(vng).Build()
	reconcileOnce(t, pullReconciler(c, "lite-gateway-scc", releaseNS), "pull-vng", "team-a")

	if _, ok := pullBinding(t, c, "team-a"); ok {
		t.Fatal("the image-pull RoleBinding stayed after the last gateway of the namespace went")
	}
}

func TestReconcileDelete_KeepsTheGrantWhileAnotherGatewayRemains(t *testing.T) {
	gone := deletingVNG("pull-vng", "team-a")
	other := makeVNG("other-vng", "team-a", nil)
	c := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(gone, other, existingPullBinding("team-a")).WithStatusSubresource(gone, other).Build()
	reconcileOnce(t, pullReconciler(c, "lite-gateway-scc", releaseNS), "pull-vng", "team-a")

	if _, ok := pullBinding(t, c, "team-a"); !ok {
		t.Fatal("the image-pull RoleBinding was removed while another gateway still uses it")
	}
}
