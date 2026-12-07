package networkgateway

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// A pass that began while member 1 was active must not create a pod from that
// view once the heartbeat has made member 0 active: it stops, asks to run
// again at once, and writes nothing.
func TestReconcile_PromotionDuringPassStopsBeforeMemberPods(t *testing.T) {
	gw := uplinkGateway("gw", "ns", &v1alpha1.GatewayHA{Mode: "ActiveStandby"})
	gw.Finalizers = []string{"vpc.rovs.ibm.com/networkgateway-cleanup"}
	gw.Status.HighAvailability = &v1alpha1.GatewayHAStatus{
		ActiveMember: 1, Epoch: 5,
		Members: []v1alpha1.HAMember{{Index: 0, UplinkVNIID: "vni-0"}, {Index: 1, UplinkVNIID: "vni-1"}},
	}
	rig := newHARig(t, gw)

	node := func(n string) *corev1.Node {
		return &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: n, Labels: map[string]string{"node-role.kubernetes.io/worker": ""}},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}}}
	}
	flipped := false
	funcs := interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		// The heartbeat promotes member 0 while the pass is at the config steps
		// that come just before the member pods.
		if _, ok := obj.(*corev1.ConfigMap); ok && !flipped {
			flipped = true
			cur := &v1alpha1.VPCNetworkGateway{}
			if err := c.Get(ctx, types.NamespacedName{Name: "gw", Namespace: "ns"}, cur); err != nil {
				return err
			}
			cur.Status.HighAvailability.ActiveMember, cur.Status.HighAvailability.Epoch = 0, 6
			if err := c.Status().Update(ctx, cur); err != nil {
				return err
			}
		}
		return c.Get(ctx, key, obj, opts...)
	}}
	cl := fake.NewClientBuilder().WithScheme(rovsTestScheme()).WithObjects(gw, node("node-a"), node("node-b")).
		WithStatusSubresource(gw).WithInterceptorFuncs(funcs).Build()
	rig.cl, rig.r.Client = cl, cl

	res, err := rig.r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "gw", Namespace: "ns"}})
	if err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if !flipped {
		t.Fatal("the promotion never happened: the test did not reach the config steps")
	}
	if !res.Requeue && res.RequeueAfter == 0 {
		t.Errorf("a stale pass must ask to run again, got %+v", res)
	}
	if res.RequeueAfter > 5*1e9 {
		t.Errorf("the rerun must be prompt, got %+v", res)
	}
	if pods := rig.podNames(t, "ns"); len(pods) != 0 {
		t.Errorf("a stale pass created pods %v", pods)
	}
	if len(rig.vnis) != 0 || len(rig.rovs.attachCalls) != 0 {
		t.Errorf("a stale pass touched VPC: creates %v attaches %+v", rig.vnis, rig.rovs.attachCalls)
	}
	ha := rig.gateway(t, "gw", "ns").Status.HighAvailability
	if ha.ActiveMember != 0 || ha.Epoch != 6 {
		t.Errorf("the heartbeat's promotion must stand, got %+v", ha)
	}
}
