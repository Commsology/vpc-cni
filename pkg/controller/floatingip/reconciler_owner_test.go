package floatingip

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const testCluster = "abc"

func generatedName() string { return network.VPCName(testCluster, "fip", "default", "test-fip") }

func ownerTags() []string {
	return []string{vpc.ClusterTag(testCluster), vpc.OwnerTag("floatingip", "default:test-fip")}
}

func newReconciler(t *testing.T, mockVPC *vpc.MockClient, objs ...*v1alpha1.FloatingIP) (*Reconciler, *record.FakeRecorder, func() *v1alpha1.FloatingIP) {
	t.Helper()
	scheme := newTestScheme()
	b := fake.NewClientBuilder().WithScheme(scheme)
	for _, o := range objs {
		b = b.WithObjects(o).WithStatusSubresource(o)
	}
	c := b.Build()
	rec := record.NewFakeRecorder(10)
	r := &Reconciler{Client: c, Scheme: scheme, VPC: mockVPC, ClusterID: testCluster, Recorder: rec}
	get := func() *v1alpha1.FloatingIP {
		got := &v1alpha1.FloatingIP{}
		if err := c.Get(context.Background(), types.NamespacedName{Name: "test-fip", Namespace: "default"}, got); err != nil {
			if apierrors.IsNotFound(err) {
				return nil
			}
			t.Fatalf("get: %v", err)
		}
		return got
	}
	return r, rec, get
}

func reconcileOnce(t *testing.T, r *Reconciler) {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "test-fip", Namespace: "default"}}); err != nil {
		t.Fatalf("Reconcile() error = %v", err)
	}
}

func unrecorded(specName string) *v1alpha1.FloatingIP {
	return &v1alpha1.FloatingIP{
		ObjectMeta: metav1.ObjectMeta{Name: "test-fip", Namespace: "default"},
		Spec:       v1alpha1.FloatingIPSpec{Zone: "z", VNIID: "vni-123", Name: specName},
	}
}

func listing(f vpc.FloatingIP) *vpc.MockClient {
	m := vpc.NewMockClient()
	m.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) { return []vpc.FloatingIP{f}, nil }
	m.UpdateFloatingIPFn = func(_ context.Context, id string, o vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: id, Target: o.TargetID}, nil
	}
	return m
}

func TestReconcile_CustomNameExistingUntaggedIsRefused(t *testing.T) {
	m := listing(vpc.FloatingIP{ID: "fip-x", CRN: "crn:x", Name: "my-fip"})
	m.ListAttachedTagsFn = func(context.Context, string) ([]string, error) { return []string{"team:other"}, nil }
	r, _, get := newReconciler(t, m, unrecorded("my-fip"))
	reconcileOnce(t, r)

	got := get()
	want := "Floating IP `my-fip` exists and is not tagged for this cluster. To use it, tag it `rovs-cluster:abc`."
	if got.Status.SyncStatus != "Failed" || got.Status.Message != want {
		t.Errorf("status = %q / %q, want Failed / %q", got.Status.SyncStatus, got.Status.Message, want)
	}
	assertReason(t, got, "RefusedReference")
	if m.CallCount("UpdateFloatingIP") != 0 || m.CallCount("CreateFloatingIP") != 0 {
		t.Errorf("no VPC write allowed, got update=%d create=%d", m.CallCount("UpdateFloatingIP"), m.CallCount("CreateFloatingIP"))
	}
	if got.Status.FIPID != "" {
		t.Errorf("FIPID = %q, want empty", got.Status.FIPID)
	}
}

func TestReconcile_CustomNameExistingTaggedIsAdoptedAndBound(t *testing.T) {
	m := listing(vpc.FloatingIP{ID: "fip-x", CRN: "crn:x", Name: "my-fip"})
	m.ListAttachedTagsFn = func(context.Context, string) ([]string, error) { return []string{vpc.ClusterTag(testCluster)}, nil }
	var bound string
	m.UpdateFloatingIPFn = func(_ context.Context, id string, o vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		bound = o.TargetID
		return &vpc.FloatingIP{ID: id, Target: o.TargetID}, nil
	}
	r, _, get := newReconciler(t, m, unrecorded("my-fip"))
	reconcileOnce(t, r)

	got := get()
	if bound != "vni-123" {
		t.Errorf("bound to %q, want vni-123", bound)
	}
	if !got.Status.Adopted || got.Status.CreatedName != "" || got.Status.FIPID != "fip-x" || got.Status.TargetVNIID != "vni-123" {
		t.Errorf("status adopted=%v createdName=%q fipID=%q target=%q", got.Status.Adopted, got.Status.CreatedName, got.Status.FIPID, got.Status.TargetVNIID)
	}
}

func TestReconcile_CustomNameBoundToThisVNIIsAdopted(t *testing.T) {
	m := listing(vpc.FloatingIP{ID: "fip-x", CRN: "crn:x", Name: "my-fip", Target: "vni-123"})
	r, _, get := newReconciler(t, m, unrecorded("my-fip"))
	reconcileOnce(t, r)

	got := get()
	if got.Status.FIPID != "fip-x" || !got.Status.Adopted || got.Status.CreatedName != "" {
		t.Errorf("status fipID=%q adopted=%v createdName=%q", got.Status.FIPID, got.Status.Adopted, got.Status.CreatedName)
	}
	if m.CallCount("UpdateFloatingIP") != 0 {
		t.Errorf("already bound; UpdateFloatingIP calls = %d", m.CallCount("UpdateFloatingIP"))
	}
}

func TestReconcile_CustomNameNotFoundIsCreated(t *testing.T) {
	m := vpc.NewMockClient()
	m.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) { return nil, nil }
	m.CreateFloatingIPFn = func(_ context.Context, o vpc.CreateFloatingIPOptions) (*vpc.FloatingIP, error) {
		if o.OwnerKind != "floatingip" || o.OwnerName != "default:test-fip" {
			t.Errorf("owner = %q/%q, want floatingip/default:test-fip", o.OwnerKind, o.OwnerName)
		}
		return &vpc.FloatingIP{ID: "fip-new", Name: o.Name, Target: o.VNIID}, nil
	}
	r, _, get := newReconciler(t, m, unrecorded("my-fip"))
	reconcileOnce(t, r)

	got := get()
	if got.Status.CreatedName != "my-fip" || got.Status.Adopted {
		t.Errorf("createdName=%q adopted=%v", got.Status.CreatedName, got.Status.Adopted)
	}
}

func TestReconcile_CustomNameLostStatusWriteRecoversAsCreated(t *testing.T) {
	m := listing(vpc.FloatingIP{ID: "fip-x", CRN: "crn:x", Name: "my-fip", Target: "vni-123"})
	m.ListAttachedTagsFn = func(context.Context, string) ([]string, error) { return ownerTags(), nil }
	r, _, get := newReconciler(t, m, unrecorded("my-fip"))
	reconcileOnce(t, r)

	got := get()
	if got.Status.CreatedName != "my-fip" || got.Status.Adopted {
		t.Errorf("createdName=%q adopted=%v, want my-fip / false", got.Status.CreatedName, got.Status.Adopted)
	}
}

func TestReconcile_GeneratedNameFoundIsOwn(t *testing.T) {
	m := listing(vpc.FloatingIP{ID: "fip-x", Name: generatedName(), Target: "vni-123"})
	r, _, get := newReconciler(t, m, unrecorded(""))
	reconcileOnce(t, r)

	got := get()
	if got.Status.CreatedName != generatedName() || got.Status.Adopted || got.Status.FIPID != "fip-x" {
		t.Errorf("createdName=%q adopted=%v fipID=%q", got.Status.CreatedName, got.Status.Adopted, got.Status.FIPID)
	}
}

func deleting(status v1alpha1.FloatingIPStatus, specName string) *v1alpha1.FloatingIP {
	now := metav1.Now()
	f := unrecorded(specName)
	f.DeletionTimestamp = &now
	f.Finalizers = []string{"vpc.rovs.ibm.com/fip-protection"}
	f.Status = status
	return f
}

func deleteMock(name, target string) *vpc.MockClient {
	m := vpc.NewMockClient()
	m.GetFloatingIPFn = func(_ context.Context, id string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: id, Name: name, Target: target}, nil
	}
	m.DeleteFloatingIPFn = func(context.Context, string) error { return nil }
	m.UpdateFloatingIPFn = func(_ context.Context, id string, o vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: id}, nil
	}
	return m
}

func TestDelete_AdoptedIsUnboundAndLeft(t *testing.T) {
	m := deleteMock("my-fip", "vni-123")
	var unbound *vpc.UpdateFloatingIPOptions
	m.UpdateFloatingIPFn = func(_ context.Context, id string, o vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		unbound = &o
		return &vpc.FloatingIP{ID: id}, nil
	}
	r, rec, get := newReconciler(t, m, deleting(v1alpha1.FloatingIPStatus{FIPID: "fip-x", TargetVNIID: "vni-123", Adopted: true}, "my-fip"))
	reconcileOnce(t, r)

	if unbound == nil || unbound.TargetID != "" {
		t.Errorf("expected UpdateFloatingIP with empty target, got %+v", unbound)
	}
	if m.CallCount("DeleteFloatingIP") != 0 {
		t.Errorf("DeleteFloatingIP calls = %d, want 0", m.CallCount("DeleteFloatingIP"))
	}
	assertLeftEvent(t, rec, "my-fip")
	if get() != nil {
		t.Errorf("finalizer should be removed")
	}
}

func assertLeftEvent(t *testing.T, rec *record.FakeRecorder, name string) {
	t.Helper()
	want := fmt.Sprintf("Normal Left Left floating IP `%s`: this operator did not create it.", name)
	for len(rec.Events) > 0 {
		if e := <-rec.Events; e == want {
			return
		}
	}
	t.Errorf("event %q not emitted", want)
}

func TestDelete_AdoptedBoundElsewhereIsLeftUntouched(t *testing.T) {
	m := deleteMock("my-fip", "vni-other")
	r, rec, get := newReconciler(t, m, deleting(v1alpha1.FloatingIPStatus{FIPID: "fip-x", TargetVNIID: "vni-123", Adopted: true}, "my-fip"))
	reconcileOnce(t, r)

	if m.CallCount("UpdateFloatingIP") != 0 || m.CallCount("DeleteFloatingIP") != 0 {
		t.Errorf("no write allowed: update=%d delete=%d", m.CallCount("UpdateFloatingIP"), m.CallCount("DeleteFloatingIP"))
	}
	assertLeftEvent(t, rec, "my-fip")
	if get() != nil {
		t.Errorf("finalizer should be removed")
	}
}

func TestDelete_GeneratedNameIsDeleted(t *testing.T) {
	m := deleteMock(generatedName(), "vni-123")
	// Status marks empty, as on a VM floating IP made before this change.
	r, _, _ := newReconciler(t, m, deleting(v1alpha1.FloatingIPStatus{FIPID: "fip-x"}, ""))
	reconcileOnce(t, r)

	if m.CallCount("DeleteFloatingIP") != 1 {
		t.Errorf("DeleteFloatingIP calls = %d, want 1", m.CallCount("DeleteFloatingIP"))
	}
}

func TestDelete_CreatedNameIsDeleted(t *testing.T) {
	m := deleteMock("my-fip", "vni-123")
	r, _, _ := newReconciler(t, m, deleting(v1alpha1.FloatingIPStatus{FIPID: "fip-x", CreatedName: "my-fip"}, "my-fip"))
	reconcileOnce(t, r)

	if m.CallCount("DeleteFloatingIP") != 1 {
		t.Errorf("DeleteFloatingIP calls = %d, want 1", m.CallCount("DeleteFloatingIP"))
	}
}

func TestDelete_CreatedNameRenamedIsLeft(t *testing.T) {
	m := deleteMock("renamed-by-someone", "vni-other")
	r, rec, get := newReconciler(t, m, deleting(v1alpha1.FloatingIPStatus{FIPID: "fip-x", CreatedName: "my-fip", TargetVNIID: "vni-123"}, "my-fip"))
	reconcileOnce(t, r)

	if m.CallCount("DeleteFloatingIP") != 0 || m.CallCount("UpdateFloatingIP") != 0 {
		t.Errorf("no write allowed: delete=%d update=%d", m.CallCount("DeleteFloatingIP"), m.CallCount("UpdateFloatingIP"))
	}
	assertLeftEvent(t, rec, "renamed-by-someone")
	if get() != nil {
		t.Errorf("finalizer should be removed")
	}
}

func assertReason(t *testing.T, got *v1alpha1.FloatingIP, reason string) {
	t.Helper()
	for _, c := range got.Status.Conditions {
		if c.Type == "Ready" && c.Reason == reason {
			return
		}
	}
	t.Errorf("Ready reason %q not set, conditions %+v", reason, got.Status.Conditions)
}

func noVNI(specName string) *v1alpha1.FloatingIP {
	f := unrecorded(specName)
	f.Spec.VNIID = ""
	return f
}

func TestReconcile_CustomNameNoVNIUntaggedIsRefused(t *testing.T) {
	m := listing(vpc.FloatingIP{ID: "fip-x", CRN: "crn:x", Name: "my-fip"})
	m.ListAttachedTagsFn = func(context.Context, string) ([]string, error) { return nil, nil }
	r, _, get := newReconciler(t, m, noVNI("my-fip"))
	reconcileOnce(t, r)

	got := get()
	if got.Status.SyncStatus != "Failed" || got.Status.FIPID != "" {
		t.Errorf("status %q fipID %q, want Failed / empty", got.Status.SyncStatus, got.Status.FIPID)
	}
	assertReason(t, got, "RefusedReference")
	if m.CallCount("UpdateFloatingIP") != 0 || m.CallCount("CreateFloatingIP") != 0 {
		t.Errorf("no VPC write allowed")
	}
}

func TestReconcile_CustomNameRecoveryOtherNamespaceIsNotCreated(t *testing.T) {
	m := listing(vpc.FloatingIP{ID: "fip-x", CRN: "crn:x", Name: "my-fip"})
	m.ListAttachedTagsFn = func(context.Context, string) ([]string, error) {
		return []string{vpc.ClusterTag(testCluster), vpc.OwnerTag("floatingip", "ns-a:test-fip")}, nil
	}
	f := unrecorded("my-fip")
	f.Namespace = "ns-b"
	r, _, _ := newReconciler(t, m, f)
	key := types.NamespacedName{Name: "test-fip", Namespace: "ns-b"}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: key}); err != nil {
		t.Fatal(err)
	}

	got := &v1alpha1.FloatingIP{}
	if err := r.Get(context.Background(), types.NamespacedName{Name: "test-fip", Namespace: "ns-b"}, got); err != nil {
		t.Fatal(err)
	}
	if got.Status.CreatedName != "" || got.Status.SyncStatus != "Failed" || got.Status.FIPID != "" {
		t.Errorf("createdName=%q status=%q fipID=%q, want refused", got.Status.CreatedName, got.Status.SyncStatus, got.Status.FIPID)
	}
	assertReason(t, got, "RefusedReference")
	if m.CallCount("UpdateFloatingIP") != 0 {
		t.Errorf("no VPC write allowed")
	}
}

func TestReconcile_CustomNameOwnedByOtherResourceIsRefused(t *testing.T) {
	m := listing(vpc.FloatingIP{ID: "fip-x", CRN: "crn:x", Name: "my-fip"})
	m.ListAttachedTagsFn = func(context.Context, string) ([]string, error) {
		return []string{vpc.ClusterTag(testCluster), "rovs-owner:vpcvirtualmachine:ns-a-vm1"}, nil
	}
	r, _, get := newReconciler(t, m, unrecorded("my-fip"))
	reconcileOnce(t, r)

	got := get()
	want := "Floating IP `my-fip` belongs to another resource (vpcvirtualmachine:ns-a-vm1)."
	if got.Status.SyncStatus != "Failed" || got.Status.Message != want || got.Status.FIPID != "" {
		t.Errorf("status %q / %q fipID %q, want Failed / %q", got.Status.SyncStatus, got.Status.Message, got.Status.FIPID, want)
	}
	assertReason(t, got, "RefusedReference")
	if m.CallCount("UpdateFloatingIP") != 0 {
		t.Errorf("no VPC write allowed")
	}
}

func TestReconcile_TagReadErrorIsPending(t *testing.T) {
	m := listing(vpc.FloatingIP{ID: "fip-x", CRN: "crn:x", Name: "my-fip"})
	m.ListAttachedTagsFn = func(context.Context, string) ([]string, error) { return nil, fmt.Errorf("boom") }
	r, _, get := newReconciler(t, m, unrecorded("my-fip"))
	res, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "test-fip", Namespace: "default"}})
	if err != nil {
		t.Fatal(err)
	}
	got := get()
	if got.Status.SyncStatus != "Pending" || got.Status.Message != "could not check spec.name: boom" {
		t.Errorf("status %q / %q", got.Status.SyncStatus, got.Status.Message)
	}
	if res.RequeueAfter != 30*time.Second {
		t.Errorf("RequeueAfter = %v, want 30s", res.RequeueAfter)
	}
	if m.CallCount("UpdateFloatingIP") != 0 || m.CallCount("CreateFloatingIP") != 0 {
		t.Errorf("no VPC write allowed")
	}
}

func TestDelete_RenamedStillBoundIsUnbound(t *testing.T) {
	m := deleteMock("renamed-by-someone", "vni-123")
	var unbound *vpc.UpdateFloatingIPOptions
	m.UpdateFloatingIPFn = func(_ context.Context, id string, o vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		unbound = &o
		return &vpc.FloatingIP{ID: id}, nil
	}
	r, _, _ := newReconciler(t, m, deleting(v1alpha1.FloatingIPStatus{FIPID: "fip-x", CreatedName: "my-fip", TargetVNIID: "vni-123"}, "my-fip"))
	reconcileOnce(t, r)

	if unbound == nil || unbound.TargetID != "" || m.CallCount("DeleteFloatingIP") != 0 {
		t.Errorf("want unbind and no delete, got unbind=%+v delete=%d", unbound, m.CallCount("DeleteFloatingIP"))
	}
}

func TestDelete_UnbindFailureEventSaysUnbind(t *testing.T) {
	m := deleteMock("my-fip", "vni-123")
	m.UpdateFloatingIPFn = func(context.Context, string, vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		return nil, fmt.Errorf("boom")
	}
	r, rec, _ := newReconciler(t, m, deleting(v1alpha1.FloatingIPStatus{FIPID: "fip-x", TargetVNIID: "vni-123", Adopted: true}, "my-fip"))
	reconcileOnce(t, r)

	e := <-rec.Events
	if !strings.Contains(e, "Failed to unbind floating IP") {
		t.Errorf("event %q should say unbind", e)
	}
}

func TestOwnerValue_NoCollisionAcrossNamespaces(t *testing.T) {
	a := &v1alpha1.FloatingIP{ObjectMeta: metav1.ObjectMeta{Namespace: "a-b", Name: "c"}}
	b := &v1alpha1.FloatingIP{ObjectMeta: metav1.ObjectMeta{Namespace: "a", Name: "b-c"}}
	ta, tb := vpc.OwnerTag(ownerKind, ownerName(a)), vpc.OwnerTag(ownerKind, ownerName(b))
	if ta == tb {
		t.Errorf("owner tags collide: %q", ta)
	}

	// The old build tagged owner floatingip/<CR name>, and a CR name may contain
	// dots. No old tag may equal the new tag of a CR in some namespace.
	for _, c := range []struct{ oldName, ns, name string }{
		{"ns-b.test", "ns-b", "test"},
		{"default.test-fip", "default", "test-fip"},
		{"a.b.c", "a", "b.c"},
	} {
		old := vpc.OwnerTag(ownerKind, c.oldName)
		cr := &v1alpha1.FloatingIP{ObjectMeta: metav1.ObjectMeta{Namespace: c.ns, Name: c.name}}
		if now := vpc.OwnerTag(ownerKind, ownerName(cr)); vpc.HasTag([]string{old}, now) {
			t.Errorf("old tag %q equals new tag for %s/%s", old, c.ns, c.name)
		}
	}
}
