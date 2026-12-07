package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	authzv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/loadbalancer"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// lbObject is a valid private load balancer with one HTTP listener and one pool.
func lbObject(ns, name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
		"kind":       "VPCLoadBalancer",
		"metadata":   map[string]interface{}{"name": name, "namespace": ns},
		"spec": map[string]interface{}{
			"exposure":  "vpc",
			"placement": map[string]interface{}{"network": "vlan100"},
			"listeners": []interface{}{
				map[string]interface{}{"name": "http", "protocol": "http", "port": int64(80), "pool": "web"},
			},
			"pools": []interface{}{
				map[string]interface{}{
					"name": "web", "protocol": "http",
					"members": map[string]interface{}{
						"selector": map[string]interface{}{"matchLabels": map[string]interface{}{"app": "web"}},
						"network":  "vlan100", "port": int64(8080),
					},
					"monitor": map[string]interface{}{"type": "http", "path": "/"},
				},
			},
		},
	}}
}

func lbRigOn(t *testing.T, k8s kubernetes.Interface, vpcClient *vpc.MockClient, objs ...*unstructured.Unstructured) (*http.ServeMux, *fakeDynamic) {
	t.Helper()
	dyn := newFakeDynClient()
	for _, o := range objs {
		if _, err := dyn.Resource(vpcLoadBalancerGVR).Namespace(o.GetNamespace()).Create(context.Background(), o, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if vpcClient == nil {
		vpcClient = vpc.NewMockClient()
	}
	mux := http.NewServeMux()
	SetupRoutesWithClusterInfo(t.Context(), mux, vpcClient, k8s, dyn, ClusterInfo{Mode: "unmanaged", VPCID: testVPC, ClusterID: "c1"})
	return mux, dyn
}

func lbRig(t *testing.T, objs ...*unstructured.Unstructured) (*http.ServeMux, *fakeDynamic, *[]authzv1.SubjectAccessReview) {
	t.Helper()
	cs, asked := k8sAllowing(func(authzv1.ResourceAttributes) bool { return true })
	mux, dyn := lbRigOn(t, cs, nil, objs...)
	return mux, dyn, asked
}

func lbBody(t *testing.T, o *unstructured.Unstructured) string {
	t.Helper()
	b, err := json.Marshal(o.Object)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func countLBs(t *testing.T, dyn *fakeDynamic, ns string) int {
	t.Helper()
	l, err := dyn.Resource(vpcLoadBalancerGVR).Namespace(ns).List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return len(l.Items)
}

func TestListLoadBalancers_AllNamespacesOrOne(t *testing.T) {
	mux, _, _ := lbRig(t, lbObject("a", "one"), lbObject("a", "two"), lbObject("b", "three"))

	for target, want := range map[string]int{"/api/v1/loadbalancers": 3, "/api/v1/loadbalancers?namespace=a": 2} {
		rec := call(mux, http.MethodGet, target, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: want 200, got %d %s", target, rec.Code, rec.Body.String())
		}
		var got []map[string]interface{}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != want {
			t.Fatalf("%s: want %d, got %d", target, want, len(got))
		}
	}
}

func TestGetLoadBalancer_UnknownIs404(t *testing.T) {
	mux, _, _ := lbRig(t, lbObject("a", "one"))

	if rec := call(mux, http.MethodGet, "/api/v1/loadbalancers/one?namespace=a", ""); rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d", rec.Code)
	}
	if rec := call(mux, http.MethodGet, "/api/v1/loadbalancers/nope?namespace=a", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("want 404, got %d", rec.Code)
	}
}

func TestCreateLoadBalancer_RefusesWithoutExposure(t *testing.T) {
	mux, dyn, _ := lbRig(t)
	o := lbObject("a", "new")
	unstructured.RemoveNestedField(o.Object, "spec", "exposure")

	rec := call(mux, http.MethodPost, "/api/v1/loadbalancers", lbBody(t, o))

	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "exposure") {
		t.Fatalf("want 400 naming exposure, got %d %s", rec.Code, rec.Body.String())
	}
	if countLBs(t, dyn, "a") != 0 {
		t.Fatal("nothing may be created")
	}
}

func TestCreateLoadBalancer_RefusesWhatTheOperatorWouldRefuse(t *testing.T) {
	cases := map[string]struct {
		edit func(o *unstructured.Unstructured)
		want string
	}{
		"missing pool": {func(o *unstructured.Unstructured) {
			ls, _, _ := unstructured.NestedSlice(o.Object, "spec", "listeners")
			ls[0].(map[string]interface{})["pool"] = "missing"
			_ = unstructured.SetNestedSlice(o.Object, ls, "spec", "listeners")
		}, `no pool is named \"missing\"`},
		"udp": {func(o *unstructured.Unstructured) {
			ls, _, _ := unstructured.NestedSlice(o.Object, "spec", "listeners")
			ls[0].(map[string]interface{})["protocol"] = "udp"
			_ = unstructured.SetNestedSlice(o.Object, ls, "spec", "listeners")
		}, "the gateway engine needs a gateway"},
		"segment": {func(o *unstructured.Unstructured) {
			_ = unstructured.SetNestedField(o.Object, "segment", "spec", "exposure")
		}, "the gateway engine needs a gateway"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			mux, dyn, _ := lbRig(t)
			o := lbObject("a", "new")
			c.edit(o)

			rec := call(mux, http.MethodPost, "/api/v1/loadbalancers", lbBody(t, o))

			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.want) {
				t.Fatalf("want 400 with %q, got %d %s", c.want, rec.Code, rec.Body.String())
			}
			if countLBs(t, dyn, "a") != 0 {
				t.Fatal("nothing may be created")
			}
		})
	}
}

func TestCreateLoadBalancer_RefusesAStatusInTheBody(t *testing.T) {
	mux, dyn, _ := lbRig(t)
	o := lbObject("a", "new")
	o.Object["status"] = map[string]interface{}{"phase": "Ready"}

	rec := call(mux, http.MethodPost, "/api/v1/loadbalancers", lbBody(t, o))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d %s", rec.Code, rec.Body.String())
	}
	if countLBs(t, dyn, "a") != 0 {
		t.Fatal("nothing may be created")
	}
}

func TestCreateLoadBalancer_AsksTheClusterForTheCallerInTheNamespace(t *testing.T) {
	mux, dyn, asked := lbRig(t)

	rec := call(mux, http.MethodPost, "/api/v1/loadbalancers", lbBody(t, lbObject("a", "new")))

	if rec.Code != http.StatusCreated {
		t.Fatalf("want 201, got %d %s", rec.Code, rec.Body.String())
	}
	if len(*asked) != 1 {
		t.Fatalf("want one access review, got %d", len(*asked))
	}
	sar := (*asked)[0].Spec
	ra := sar.ResourceAttributes
	if sar.User != "alice" || ra.Namespace != "a" || ra.Verb != "create" || ra.Group != "vpc.rovs.ibm.com" || ra.Resource != "vpcloadbalancers" {
		t.Fatalf("wrong review: user %q %+v", sar.User, *ra)
	}
	if countLBs(t, dyn, "a") != 1 {
		t.Fatal("the load balancer was not created")
	}
}

func TestCreateLoadBalancer_CallerWithoutNamespaceRightIs403AndWritesNothing(t *testing.T) {
	cs, _ := k8sAllowing(func(authzv1.ResourceAttributes) bool { return false })
	mux, dyn := lbRigOn(t, cs, nil)

	rec := call(mux, http.MethodPost, "/api/v1/loadbalancers", lbBody(t, lbObject("a", "new")))

	if rec.Code != http.StatusForbidden {
		t.Fatalf("want 403, got %d %s", rec.Code, rec.Body.String())
	}
	if countLBs(t, dyn, "a") != 0 {
		t.Fatal("nothing may be created")
	}
}

func TestCreateLoadBalancer_NoCallerIs401(t *testing.T) {
	mux, dyn, _ := lbRig(t)

	rec := callAs(mux, nil, http.MethodPost, "/api/v1/loadbalancers", lbBody(t, lbObject("a", "new")))

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("want 401, got %d %s", rec.Code, rec.Body.String())
	}
	if countLBs(t, dyn, "a") != 0 {
		t.Fatal("nothing may be created")
	}
}

func TestCreateLoadBalancer_ReviewErrorIs503(t *testing.T) {
	cs := fake.NewSimpleClientset()
	cs.PrependReactor("create", "subjectaccessreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, context.DeadlineExceeded
	})
	mux, dyn := lbRigOn(t, cs, nil)

	rec := call(mux, http.MethodPost, "/api/v1/loadbalancers", lbBody(t, lbObject("a", "new")))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d %s", rec.Code, rec.Body.String())
	}
	if countLBs(t, dyn, "a") != 0 {
		t.Fatal("nothing may be created")
	}
}

func TestUpdateLoadBalancer_ReplacesSpecKeepsMetadata(t *testing.T) {
	stored := lbObject("a", "web")
	stored.SetLabels(map[string]string{"team": "a"})
	stored.SetGeneration(3)
	mux, dyn, asked := lbRig(t, stored)

	edit := lbObject("a", "web")
	edit.SetGeneration(3)
	_ = unstructured.SetNestedField(edit.Object, "public", "spec", "exposure")
	rec := call(mux, http.MethodPut, "/api/v1/loadbalancers/web?namespace=a", lbBody(t, edit))

	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d %s", rec.Code, rec.Body.String())
	}
	got, _ := dyn.Resource(vpcLoadBalancerGVR).Namespace("a").Get(context.Background(), "web", metav1.GetOptions{})
	if exp, _, _ := unstructured.NestedString(got.Object, "spec", "exposure"); exp != "public" {
		t.Fatalf("spec not replaced: exposure %q", exp)
	}
	if got.GetLabels()["team"] != "a" {
		t.Fatal("stored labels must be kept")
	}
	if ra := (*asked)[0].Spec.ResourceAttributes; ra.Verb != "update" || ra.Name != "web" {
		t.Fatalf("want an update review on web, got %+v", *ra)
	}
}

func TestUpdateLoadBalancer_NeedsTheGenerationThatWasRead(t *testing.T) {
	mux, _, _ := lbRig(t, lbObject("a", "web"))

	rec := call(mux, http.MethodPut, "/api/v1/loadbalancers/web?namespace=a", lbBody(t, lbObject("a", "web")))

	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "generation") {
		t.Fatalf("want 400 naming generation, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestUpdateLoadBalancer_StatusChangeSinceTheReadIsNotAConflict(t *testing.T) {
	stored := lbObject("a", "web")
	stored.SetGeneration(3)
	stored.SetResourceVersion("90")
	mux, dyn, _ := lbRig(t, stored)
	// Like the API server: an update with an old resourceVersion is a conflict.
	dyn.PrependReactor("update", "vpcloadbalancers", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.(k8stesting.UpdateAction).GetObject().(*unstructured.Unstructured).GetResourceVersion() != "90" {
			return true, nil, apierrors.NewConflict(vpcLoadBalancerGVR.GroupResource(), "web", nil)
		}
		return false, nil, nil
	})
	edit := lbObject("a", "web")
	edit.SetGeneration(3)
	edit.SetResourceVersion("12")

	rec := call(mux, http.MethodPut, "/api/v1/loadbalancers/web?namespace=a", lbBody(t, edit))

	if rec.Code != http.StatusOK {
		t.Fatalf("an operator status write must not refuse the edit: got %d %s", rec.Code, rec.Body.String())
	}
}

func TestUpdateLoadBalancer_SpecChangedSinceTheReadIs409(t *testing.T) {
	stored := lbObject("a", "web")
	stored.SetGeneration(4)
	mux, dyn, _ := lbRig(t, stored)
	edit := lbObject("a", "web")
	edit.SetGeneration(3)
	_ = unstructured.SetNestedField(edit.Object, "public", "spec", "exposure")

	rec := call(mux, http.MethodPut, "/api/v1/loadbalancers/web?namespace=a", lbBody(t, edit))

	if rec.Code != http.StatusConflict {
		t.Fatalf("want 409, got %d %s", rec.Code, rec.Body.String())
	}
	got, _ := dyn.Resource(vpcLoadBalancerGVR).Namespace("a").Get(context.Background(), "web", metav1.GetOptions{})
	if exp, _, _ := unstructured.NestedString(got.Object, "spec", "exposure"); exp != "vpc" {
		t.Fatal("the newer spec must not be overwritten")
	}
}

func TestUpdateLoadBalancer_CallerWithoutNamespaceRightIs403(t *testing.T) {
	cs, _ := k8sAllowing(func(ra authzv1.ResourceAttributes) bool { return ra.Verb != "update" })
	stored := lbObject("a", "web")
	stored.SetGeneration(1)
	mux, _ := lbRigOn(t, cs, nil, stored)
	edit := lbObject("a", "web")
	edit.SetGeneration(1)

	if rec := call(mux, http.MethodPut, "/api/v1/loadbalancers/web?namespace=a", lbBody(t, edit)); rec.Code != http.StatusForbidden {
		t.Fatalf("want 403, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestUpdateLoadBalancer_ConflictOnEveryTryIs409(t *testing.T) {
	cs, _ := k8sAllowing(func(authzv1.ResourceAttributes) bool { return true })
	stored := lbObject("a", "web")
	stored.SetGeneration(1)
	mux, dyn := lbRigOn(t, cs, nil, stored)
	tries := 0
	dyn.PrependReactor("update", "vpcloadbalancers", func(k8stesting.Action) (bool, runtime.Object, error) {
		tries++
		return true, nil, apierrors.NewConflict(vpcLoadBalancerGVR.GroupResource(), "web", nil)
	})
	edit := lbObject("a", "web")
	edit.SetGeneration(1)

	rec := call(mux, http.MethodPut, "/api/v1/loadbalancers/web?namespace=a", lbBody(t, edit))

	if rec.Code != http.StatusConflict {
		t.Fatalf("want 409, got %d %s", rec.Code, rec.Body.String())
	}
	if tries != 2 {
		t.Fatalf("want one retry after a conflict, got %d tries", tries)
	}
}

func TestDeleteLoadBalancer_AsksForDeleteRight(t *testing.T) {
	cs, asked := k8sAllowing(func(ra authzv1.ResourceAttributes) bool { return ra.Verb != "delete" })
	mux, dyn := lbRigOn(t, cs, nil, lbObject("a", "web"))

	rec := call(mux, http.MethodDelete, "/api/v1/loadbalancers/web?namespace=a", "")

	if rec.Code != http.StatusForbidden {
		t.Fatalf("want 403, got %d %s", rec.Code, rec.Body.String())
	}
	if ra := (*asked)[0].Spec.ResourceAttributes; ra.Verb != "delete" || ra.Name != "web" || ra.Namespace != "a" {
		t.Fatalf("wrong review %+v", *ra)
	}
	if countLBs(t, dyn, "a") != 1 {
		t.Fatal("nothing may be deleted")
	}
}

func TestDeleteLoadBalancer_Deletes(t *testing.T) {
	mux, dyn, _ := lbRig(t, lbObject("a", "web"))

	if rec := call(mux, http.MethodDelete, "/api/v1/loadbalancers/web?namespace=a", ""); rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d %s", rec.Code, rec.Body.String())
	}
	if countLBs(t, dyn, "a") != 0 {
		t.Fatal("not deleted")
	}
}

// vpcVMObject is a VPCVirtualMachine with one network and an address on it.
func vpcVMObject(ns, name, app, network, ip string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
		"kind":       "VPCVirtualMachine",
		"metadata":   map[string]interface{}{"name": name, "namespace": ns, "labels": map[string]interface{}{"app": app}},
		"spec": map[string]interface{}{
			"networks": []interface{}{map[string]interface{}{"name": "nic1", "cudnRef": network}},
		},
		"status": map[string]interface{}{
			"networks": []interface{}{map[string]interface{}{"name": "nic1", "ip": ip}},
		},
	}}
}

func addVPCVMs(t *testing.T, dyn *fakeDynamic, vms ...*unstructured.Unstructured) {
	t.Helper()
	for _, o := range vms {
		if _, err := dyn.Resource(vpcvmGVR).Namespace(o.GetNamespace()).Create(context.Background(), o, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
}

func previewBody(ns string, selector map[string]interface{}) string {
	b, _ := json.Marshal(map[string]interface{}{
		"namespace": ns,
		"pool": map[string]interface{}{
			"name": "web", "protocol": "http",
			"members": map[string]interface{}{"selector": selector, "network": "vlan100", "port": 8080},
			"monitor": map[string]interface{}{"type": "http"},
		},
	})
	return string(b)
}

type previewAnswer struct {
	Members []struct {
		VM      string `json:"vm"`
		Address string `json:"address"`
	} `json:"members"`
}

func TestPreviewMembers_MatchesLabelsInTheNamespaceOnly(t *testing.T) {
	mux, dyn, _ := lbRig(t)
	addVPCVMs(t, dyn,
		vpcVMObject("a", "web1", "web", "vlan100", "10.0.0.5"),
		vpcVMObject("b", "web2", "web", "vlan100", "10.0.0.6"),
		vpcVMObject("a", "db1", "db", "vlan100", "10.0.0.7"))

	rec := call(mux, http.MethodPost, "/api/v1/loadbalancers/preview",
		previewBody("a", map[string]interface{}{"matchLabels": map[string]interface{}{"app": "web"}}))

	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d %s", rec.Code, rec.Body.String())
	}
	var got previewAnswer
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if len(got.Members) != 1 || got.Members[0].VM != "web1" || got.Members[0].Address != "10.0.0.5" {
		t.Fatalf("want only web1 at 10.0.0.5, got %+v", got.Members)
	}
}

func TestPreviewMembers_EmptySelectorPicksNoVMs(t *testing.T) {
	mux, dyn, _ := lbRig(t)
	addVPCVMs(t, dyn, vpcVMObject("a", "web1", "web", "vlan100", "10.0.0.5"))

	rec := call(mux, http.MethodPost, "/api/v1/loadbalancers/preview", previewBody("a", map[string]interface{}{}))

	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"members":[]`) {
		t.Fatalf("want 200 with an empty list, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestPreviewMembers_NeedsTheNamespaceRight(t *testing.T) {
	cs, asked := k8sAllowing(func(authzv1.ResourceAttributes) bool { return false })
	mux, _ := lbRigOn(t, cs, nil)

	rec := call(mux, http.MethodPost, "/api/v1/loadbalancers/preview", previewBody("a", map[string]interface{}{}))

	if rec.Code != http.StatusForbidden {
		t.Fatalf("want 403, got %d %s", rec.Code, rec.Body.String())
	}
	if ra := (*asked)[0].Spec.ResourceAttributes; ra.Verb != "create" || ra.Namespace != "a" {
		t.Fatalf("wrong review %+v", *ra)
	}
}

// lbWithVPCStatus is lbObject with status naming a VPC load balancer.
func lbWithVPCStatus(ns, name, vpcName string) *unstructured.Unstructured {
	o := lbObject(ns, name)
	o.Object["status"] = map[string]interface{}{
		"phase":           "Ready",
		"vpcLoadBalancer": map[string]interface{}{"id": "r010-lb1", "name": vpcName},
		"pools": []interface{}{map[string]interface{}{"name": "web", "members": []interface{}{
			map[string]interface{}{"vm": "web1", "address": "10.0.0.5", "port": int64(8080), "weight": int64(0), "health": "ok"},
		}}},
	}
	return o
}

type membersAnswer struct {
	Source  string `json:"source"`
	Stale   bool   `json:"stale"`
	Message string `json:"message"`
	Pools   []struct {
		Name    string `json:"name"`
		Members []struct {
			VM, Address, Health string
		} `json:"members"`
	} `json:"pools"`
}

func membersOf(t *testing.T, mux *http.ServeMux) membersAnswer {
	t.Helper()
	rec := call(mux, http.MethodGet, "/api/v1/loadbalancers/web/members?namespace=a", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d %s", rec.Code, rec.Body.String())
	}
	var got membersAnswer
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

func healthRig(t *testing.T, mock *vpc.MockClient, lb *unstructured.Unstructured) *http.ServeMux {
	t.Helper()
	cs, _ := k8sAllowing(func(authzv1.ResourceAttributes) bool { return true })
	mux, dyn := lbRigOn(t, cs, mock, lb)
	addVPCVMs(t, dyn, vpcVMObject("a", "web1", "web", "vlan100", "10.0.0.5"))
	return mux
}

func TestMemberHealth_ReadsTheVPC(t *testing.T) {
	gen := loadbalancer.GeneratedName("c1", "a", "web")
	mock := vpc.NewMockClient()
	mock.GetLoadBalancerFn = func(_ context.Context, id string) (*vpc.LoadBalancer, error) {
		return &vpc.LoadBalancer{ID: id, Name: gen, Pools: []vpc.LBPoolRef{{ID: "p1", Name: "web"}}}, nil
	}
	mock.ListLoadBalancerPoolMembersFn = func(_ context.Context, lbID, poolID string) ([]vpc.LBMemberState, error) {
		return []vpc.LBMemberState{{LBMemberSpec: vpc.LBMemberSpec{Address: "10.0.0.5", Port: 8080}, Health: "faulted"}}, nil
	}
	mux := healthRig(t, mock, lbWithVPCStatus("a", "web", gen))

	got := membersOf(t, mux)

	if got.Source != "vpc" || got.Stale || len(got.Pools) != 1 || len(got.Pools[0].Members) != 1 {
		t.Fatalf("want one live pool, got %+v", got)
	}
	if m := got.Pools[0].Members[0]; m.Health != "faulted" || m.VM != "web1" {
		t.Fatalf("want web1 faulted, got %+v", m)
	}
}

func TestMemberHealth_VPCFailsFallsBackToStatus(t *testing.T) {
	gen := loadbalancer.GeneratedName("c1", "a", "web")
	mock := vpc.NewMockClient()
	mock.GetLoadBalancerFn = func(context.Context, string) (*vpc.LoadBalancer, error) {
		return nil, context.DeadlineExceeded
	}
	mux := healthRig(t, mock, lbWithVPCStatus("a", "web", gen))

	got := membersOf(t, mux)

	if got.Source != "status" || !got.Stale || len(got.Pools) != 1 || got.Pools[0].Members[0].Health != "ok" {
		t.Fatalf("want the recorded status, marked stale, got %+v", got)
	}
}

func TestMemberHealth_NeverReadsALoadBalancerWithAnotherName(t *testing.T) {
	mock := vpc.NewMockClient()
	called := false
	mock.GetLoadBalancerFn = func(context.Context, string) (*vpc.LoadBalancer, error) {
		called = true
		return &vpc.LoadBalancer{ID: "r010-lb1", Name: "someone-elses"}, nil
	}
	mux := healthRig(t, mock, lbWithVPCStatus("a", "web", "someone-elses"))

	got := membersOf(t, mux)

	if called {
		t.Fatal("a load balancer without the generated name must not be read")
	}
	if got.Source != "status" {
		t.Fatalf("want source status, got %+v", got)
	}
}

func TestMemberHealth_NoVPCLoadBalancerYet(t *testing.T) {
	mux := healthRig(t, vpc.NewMockClient(), lbObject("a", "web"))

	got := membersOf(t, mux)

	if got.Source != "status" || len(got.Pools) != 0 || got.Message != "The VPC load balancer is not created yet." {
		t.Fatalf("got %+v", got)
	}
}

func TestMemberHealth_GatewayEngineUsesTheRouterReport(t *testing.T) {
	gen := loadbalancer.GeneratedName("c1", "a", "web")
	mock := vpc.NewMockClient()
	o := lbWithVPCStatus("a", "web", gen)
	_ = unstructured.SetNestedField(o.Object, "gateway", "status", "engine")
	unstructured.RemoveNestedField(o.Object, "status", "vpcLoadBalancer")
	mux := healthRig(t, mock, o)

	got := membersOf(t, mux)

	if got.Source != "status" || got.Stale || got.Message != "Health is the gateway router's report, refreshed every minute." || len(got.Pools) != 1 {
		t.Fatalf("want the router's report from status, got %+v", got)
	}
	if mock.CallCount("GetLoadBalancer") != 0 {
		t.Fatal("a gateway load balancer has nothing in the VPC to read")
	}
}
