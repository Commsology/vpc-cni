package tenant

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

type tagStore struct {
	mu       sync.Mutex
	tags     map[string][]string
	attached map[string][]string
	failOn   string
}

func vniObj(ns, name, id string) *v1alpha1.VirtualNetworkInterface {
	return &v1alpha1.VirtualNetworkInterface{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("u-" + id)},
		Status:     v1alpha1.VNIStatus{VNIID: id},
	}
}

func backfillSetup(t *testing.T, store *tagStore, spec v1alpha1.TenantSpec, objs ...client.Object) (*Reconciler, client.Client, *vpc.MockClient) {
	t.Helper()
	r, c := setup(t, okHeadroom(), append([]client.Object{tnt("a", 0, spec)}, objs...)...)
	m := vpc.NewMockClient()
	m.GetVNIFn = func(_ context.Context, id string) (*vpc.VNI, error) { return &vpc.VNI{ID: id, CRN: "crn:" + id}, nil }
	m.GetFloatingIPFn = func(_ context.Context, id string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: id, CRN: "crn:" + id}, nil
	}
	m.GetPublicAddressRangeFn = func(_ context.Context, id string) (*vpc.PublicAddressRange, error) {
		return &vpc.PublicAddressRange{ID: id, CRN: "crn:" + id}, nil
	}
	m.ListAttachedTagsFn = func(_ context.Context, crn string) ([]string, error) {
		store.mu.Lock()
		defer store.mu.Unlock()
		return store.tags[crn], nil
	}
	m.AttachTagsFn = func(_ context.Context, crn string, tags []string) error {
		store.mu.Lock()
		defer store.mu.Unlock()
		if crn == store.failOn {
			return errors.New("tag service down")
		}
		store.attached[crn] = append(store.attached[crn], tags...)
		return nil
	}
	r.VPC, r.ClusterID = m, "c1"
	return r, c, m
}

func newStore(tags map[string][]string) *tagStore {
	return &tagStore{tags: tags, attached: map[string][]string{}}
}

var ours = vpc.ClusterTag("c1")

func TestBackfill_TagsMissingTenantTag(t *testing.T) {
	st := newStore(map[string][]string{"crn:vni-1": {ours}})
	r, c, _ := backfillSetup(t, st, v1alpha1.TenantSpec{Namespaces: []string{"x"}}, vniObj("x", "v", "vni-1"))
	got := run(t, r, c, "a")
	if a := st.attached["crn:vni-1"]; len(a) != 1 || a[0] != "rovs-tenant:a" {
		t.Fatalf("attached = %v, want [rovs-tenant:a]", st.attached)
	}
	if cd := cond(got, "UntaggedResources"); cd == nil || cd.Status != metav1.ConditionFalse || len(got.Status.Untagged) != 0 {
		t.Fatalf("UntaggedResources = %v, untagged = %v; a done backfill leaves nothing untagged", cd, got.Status.Untagged)
	}
}

func TestBackfill_SkipsAlreadyTagged(t *testing.T) {
	st := newStore(map[string][]string{"crn:vni-1": {ours, "rovs-tenant:a"}})
	r, c, m := backfillSetup(t, st, v1alpha1.TenantSpec{Namespaces: []string{"x"}}, vniObj("x", "v", "vni-1"))
	run(t, r, c, "a")
	if n := m.CallCount("AttachTags"); n != 0 {
		t.Fatalf("%d attach calls for a resource that already has the tag", n)
	}
}

func TestBackfill_NotOursIsLeftAlone(t *testing.T) {
	st := newStore(map[string][]string{"crn:vni-1": {"rovs-cluster:other"}})
	r, c, m := backfillSetup(t, st, v1alpha1.TenantSpec{Namespaces: []string{"x"}}, vniObj("x", "v", "vni-1"))
	got := run(t, r, c, "a")
	if n := m.CallCount("AttachTags"); n != 0 || len(got.Status.Untagged) != 0 {
		t.Fatalf("a resource this cluster did not create is not ours to tag: %d attaches, untagged %v", n, got.Status.Untagged)
	}
}

func TestBackfill_OtherTenantTagListedNotChanged(t *testing.T) {
	st := newStore(map[string][]string{"crn:vni-1": {ours, "rovs-tenant:b"}})
	r, c, m := backfillSetup(t, st, v1alpha1.TenantSpec{Namespaces: []string{"x"}}, vniObj("x", "v", "vni-1"))
	got := run(t, r, c, "a")
	if n := m.CallCount("AttachTags"); n != 0 {
		t.Fatalf("a resource tagged for another tenant must not be retagged")
	}
	want := `VirtualNetworkInterface/vni-1: tagged for tenant "b"`
	if len(got.Status.Untagged) != 1 || got.Status.Untagged[0] != want {
		t.Fatalf("untagged = %v, want [%s]", got.Status.Untagged, want)
	}
	if cd := cond(got, "UntaggedResources"); cd == nil || cd.Status != metav1.ConditionTrue {
		t.Fatalf("UntaggedResources = %v, want True", cd)
	}
}

func TestBackfill_AttachFailureListed(t *testing.T) {
	st := newStore(map[string][]string{"crn:vni-1": {ours}})
	st.failOn = "crn:vni-1"
	r, c, _ := backfillSetup(t, st, v1alpha1.TenantSpec{Namespaces: []string{"x"}}, vniObj("x", "v", "vni-1"))
	got := run(t, r, c, "a")
	if len(got.Status.Untagged) != 1 || !strings.Contains(got.Status.Untagged[0], "tag service down") {
		t.Fatalf("untagged = %v, want the attach failure", got.Status.Untagged)
	}
}

func TestBackfill_OncePerRun(t *testing.T) {
	st := newStore(map[string][]string{"crn:vni-1": {ours}})
	r, c, m := backfillSetup(t, st, v1alpha1.TenantSpec{Namespaces: []string{"x"}}, vniObj("x", "v", "vni-1"))
	run(t, r, c, "a")
	run(t, r, c, "a")
	if n, l := m.CallCount("AttachTags"), m.CallCount("ListAttachedTags"); n != 1 || l != 1 {
		t.Fatalf("%d attaches and %d tag reads over two reconciles, want 1 and 1", n, l)
	}
}

func TestBackfill_DryRunTagsNothing(t *testing.T) {
	st := newStore(map[string][]string{"crn:vni-1": {ours}})
	r, c, m := backfillSetup(t, st, v1alpha1.TenantSpec{Namespaces: []string{"x"}, DryRun: true}, vniObj("x", "v", "vni-1"))
	run(t, r, c, "a")
	if n := m.CallCount("AttachTags") + m.CallCount("ListAttachedTags") + m.CallCount("GetVNI"); n != 0 {
		t.Fatalf("dry run made %d VPC calls, want none", n)
	}
}

func TestBackfill_GatewayResourcesAndAdoptedSkipped(t *testing.T) {
	st := newStore(map[string][]string{"crn:up-1": {ours}, "crn:fip-1": {ours}, "crn:par-1": {ours}})
	g := &v1alpha1.VPCNetworkGateway{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: "g", UID: "g1"},
		Status: v1alpha1.VPCNetworkGatewayStatus{UplinkVNIID: "up-1", FloatingIPID: "fip-1", PublicAddressRangeID: "par-1", PublicAddressRangeAdopted: true}}
	r, c, _ := backfillSetup(t, st, v1alpha1.TenantSpec{Namespaces: []string{"x"}}, g)
	run(t, r, c, "a")
	for _, crn := range []string{"crn:up-1", "crn:fip-1"} {
		if len(st.attached[crn]) != 1 {
			t.Errorf("%s not tagged: %v", crn, st.attached)
		}
	}
	if len(st.attached["crn:par-1"]) != 0 {
		t.Errorf("an adopted range was not made by the cluster and must not be tagged")
	}
}

func TestBackfill_HAGatewayTagsEveryMembersUplinkVNI(t *testing.T) {
	st := newStore(map[string][]string{"crn:up-0": {ours}, "crn:up-1": {ours}})
	g := &v1alpha1.VPCNetworkGateway{ObjectMeta: metav1.ObjectMeta{Namespace: "x", Name: "g", UID: "g1"},
		Spec: v1alpha1.VPCNetworkGatewaySpec{HighAvailability: &v1alpha1.GatewayHA{Mode: "ActiveStandby"}},
		Status: v1alpha1.VPCNetworkGatewayStatus{UplinkVNIID: "up-0", HighAvailability: &v1alpha1.GatewayHAStatus{
			Members: []v1alpha1.HAMember{{Index: 0, UplinkVNIID: "up-0"}, {Index: 1, UplinkVNIID: "up-1"}}}}}
	r, c, _ := backfillSetup(t, st, v1alpha1.TenantSpec{Namespaces: []string{"x"}}, g)
	run(t, r, c, "a")
	for _, crn := range []string{"crn:up-0", "crn:up-1"} {
		if len(st.attached[crn]) != 1 {
			t.Errorf("%s not tagged: %v", crn, st.attached)
		}
	}
}
