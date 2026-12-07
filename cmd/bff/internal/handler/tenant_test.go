package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func putTenant(t *testing.T, dyn *fakeDynamic, name string, spec, status map[string]interface{}) {
	t.Helper()
	obj := map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1", "kind": "Tenant",
		"metadata": map[string]interface{}{"name": name},
		"spec":     spec,
	}
	if status != nil {
		obj["status"] = status
	}
	if _, err := dyn.Resource(tenantGVR).Create(context.Background(), &unstructured.Unstructured{Object: obj}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func putCR(t *testing.T, dyn *fakeDynamic, gvr interface{}, kind, name string, status map[string]interface{}) {
	t.Helper()
	obj := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1", "kind": kind,
		"metadata": map[string]interface{}{"name": name, "namespace": "team-a"},
		"status":   status,
	}}
	var err error
	switch kind {
	case "FloatingIP":
		_, err = dyn.Resource(floatingIPCRGVR).Namespace("team-a").Create(context.Background(), obj, metav1.CreateOptions{})
	case "VPCNetworkGateway":
		_, err = dyn.Resource(vpcNetworkGatewayGVR).Namespace("team-a").Create(context.Background(), obj, metav1.CreateOptions{})
	}
	if err != nil {
		t.Fatal(err)
	}
}

func serveTenants(h *TenantHandler, method, target, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.Serve(rec, httptest.NewRequest(method, target, strings.NewReader(body)))
	return rec
}

func TestTenants_List(t *testing.T) {
	dyn := newFakeDynClient()
	putTenant(t, dyn, "a", map[string]interface{}{"namespaces": []interface{}{"team-a"}, "quota": map[string]interface{}{"floatingIPs": int64(5)}},
		map[string]interface{}{"used": map[string]interface{}{"floatingIPs": int64(3)}})
	putTenant(t, dyn, "b", map[string]interface{}{"namespaces": []interface{}{"team-b"}, "dryRun": true}, nil)
	rec := serveTenants(NewTenantHandler(vpc.NewMockClient(), dyn, testVPC, "abc"), http.MethodGet, "/api/v1/tenants", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body)
	}
	var got []model.TenantResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "a" || got[0].Used.FloatingIPs != 3 || got[0].Quota.FloatingIPs == nil || *got[0].Quota.FloatingIPs != 5 || !got[1].DryRun {
		t.Fatalf("got %+v", got)
	}
}

func TestTenants_GetIncludesUntaggedAndWouldRefuse(t *testing.T) {
	dyn := newFakeDynClient()
	putTenant(t, dyn, "a", map[string]interface{}{"namespaces": []interface{}{"team-a"}},
		map[string]interface{}{"untagged": []interface{}{"FloatingIP/f1: tagged for tenant \"b\""}, "wouldRefuse": []interface{}{"VPCVirtualMachine/team-a/v: nope"}})
	h := NewTenantHandler(vpc.NewMockClient(), dyn, testVPC, "abc")
	rec := serveTenants(h, http.MethodGet, "/api/v1/tenants/a", "")
	var got model.TenantDetailResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%d %v %s", rec.Code, err, rec.Body)
	}
	if len(got.Untagged) != 1 || len(got.WouldRefuse) != 1 {
		t.Fatalf("got %+v", got)
	}
	if rec := serveTenants(h, http.MethodGet, "/api/v1/tenants/none", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown tenant: %d", rec.Code)
	}
}

func unassignedMock() *vpc.MockClient {
	m := vpc.NewMockClient()
	m.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) {
		return []vpc.FloatingIP{
			{ID: "f-free", Name: "console-free", CRN: "crn:free", Address: "1.1.1.1"},
			{ID: "f-mine", Name: "console-mine", CRN: "crn:mine"},
			{ID: "f-gone", Name: "console-gone", CRN: "crn:gone"},
			{ID: "f-theirs", Name: "theirs", CRN: "crn:theirs"},
			{ID: "f-cr", Name: "rovs-abc-fip-x", CRN: "crn:cr"},
		}, nil
	}
	m.ListPublicAddressRangesFn = func(context.Context, string) ([]vpc.PublicAddressRange, error) {
		return []vpc.PublicAddressRange{{ID: "p-free", Name: "console-par", CRN: "crn:pfree", CIDR: "2.2.2.0/32", VPCID: testVPC}}, nil
	}
	m.ListAttachedTagsFn = func(_ context.Context, crn string) ([]string, error) {
		switch crn {
		case "crn:free", "crn:pfree", "crn:cr":
			return []string{"rovs-cluster:abc"}, nil
		case "crn:mine":
			return []string{"rovs-cluster:abc", "rovs-tenant:a"}, nil
		case "crn:gone":
			return []string{"rovs-cluster:abc", "rovs-tenant:gone"}, nil
		}
		return nil, nil
	}
	return m
}

func TestUnassigned_ListsOursWithoutTenantTagAndMarksOrphaned(t *testing.T) {
	dyn := newFakeDynClient()
	putTenant(t, dyn, "a", map[string]interface{}{"namespaces": []interface{}{"team-a"}}, nil)
	putCR(t, dyn, nil, "FloatingIP", "x", map[string]interface{}{"fipID": "f-cr"})
	rec := serveTenants(NewTenantHandler(unassignedMock(), dyn, testVPC, "abc"), http.MethodGet, "/api/v1/tenants/unassigned", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d: %s", rec.Code, rec.Body)
	}
	var got []model.UnassignedResourceResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	by := map[string]model.UnassignedResourceResponse{}
	for _, g := range got {
		by[g.ID] = g
	}
	if len(got) != 3 {
		t.Fatalf("got %+v, want f-free, f-gone and p-free only (tagged for a live tenant, not ours, or made by a custom resource are left out)", got)
	}
	if by["f-free"].Kind != "floatingIP" || by["f-free"].Orphaned || by["p-free"].Kind != "publicAddressRange" {
		t.Fatalf("got %+v", by)
	}
	if g := by["f-gone"]; !g.Orphaned || g.FormerTenant != "gone" {
		t.Fatalf("f-gone = %+v, want orphaned from tenant gone", g)
	}
}

func TestUnassigned_CachedFor60s(t *testing.T) {
	dyn := newFakeDynClient()
	m := unassignedMock()
	h := NewTenantHandler(m, dyn, testVPC, "abc")
	now := time.Now()
	h.now = func() time.Time { return now }
	serveTenants(h, http.MethodGet, "/api/v1/tenants/unassigned", "")
	serveTenants(h, http.MethodGet, "/api/v1/tenants/unassigned", "")
	if n := m.CallCount("ListFloatingIPs"); n != 1 {
		t.Fatalf("%d list calls inside 60s, want 1", n)
	}
	now = now.Add(61 * time.Second)
	serveTenants(h, http.MethodGet, "/api/v1/tenants/unassigned", "")
	if n := m.CallCount("ListFloatingIPs"); n != 2 {
		t.Fatalf("%d list calls after 60s, want 2", n)
	}
}

func assignMock(attached *[]string) *vpc.MockClient {
	m := unassignedMock()
	m.GetFloatingIPFn = func(_ context.Context, id string) (*vpc.FloatingIP, error) {
		switch id {
		case "f-free":
			return &vpc.FloatingIP{ID: id, Name: "console-free", CRN: "crn:free"}, nil
		case "f-mine":
			return &vpc.FloatingIP{ID: id, Name: "console-mine", CRN: "crn:mine"}, nil
		case "f-gone":
			return &vpc.FloatingIP{ID: id, Name: "console-gone", CRN: "crn:gone"}, nil
		case "f-theirs":
			return &vpc.FloatingIP{ID: id, Name: "theirs", CRN: "crn:theirs"}, nil
		}
		return nil, context.DeadlineExceeded
	}
	m.AttachTagsFn = func(_ context.Context, crn string, tags []string) error {
		*attached = append(*attached, crn+" "+strings.Join(tags, ","))
		return nil
	}
	return m
}

func TestAssign(t *testing.T) {
	dyn := newFakeDynClient()
	putTenant(t, dyn, "a", map[string]interface{}{"namespaces": []interface{}{"team-a"}}, nil)
	putTenant(t, dyn, "b", map[string]interface{}{"namespaces": []interface{}{"team-b"}}, nil)
	for _, c := range []struct {
		name, target, body string
		want               int
	}{
		{"not ours", "/api/v1/tenants/a/assign", `{"kind":"floatingIP","id":"f-theirs"}`, http.StatusNotFound},
		{"unknown id", "/api/v1/tenants/a/assign", `{"kind":"floatingIP","id":"nope"}`, http.StatusNotFound},
		{"unknown tenant", "/api/v1/tenants/zzz/assign", `{"kind":"floatingIP","id":"f-free"}`, http.StatusNotFound},
		{"another existing tenant's", "/api/v1/tenants/b/assign", `{"kind":"floatingIP","id":"f-mine"}`, http.StatusConflict},
		{"bad kind", "/api/v1/tenants/a/assign", `{"kind":"vm","id":"f-free"}`, http.StatusBadRequest},
	} {
		var attached []string
		rec := serveTenants(NewTenantHandler(assignMock(&attached), dyn, testVPC, "abc"), http.MethodPost, c.target, c.body)
		if rec.Code != c.want || len(attached) != 0 {
			t.Errorf("%s: got %d (%s), attaches %v; want %d and none", c.name, rec.Code, strings.TrimSpace(rec.Body.String()), attached, c.want)
		}
	}
	var attached []string
	rec := serveTenants(NewTenantHandler(assignMock(&attached), dyn, testVPC, "abc"), http.MethodPost, "/api/v1/tenants/a/assign", `{"kind":"floatingIP","id":"f-free"}`)
	if rec.Code != http.StatusNoContent || len(attached) != 1 || attached[0] != "crn:free rovs-tenant:a" {
		t.Fatalf("got %d, attaches %v", rec.Code, attached)
	}
}

func TestAssign_OrphanedAddressIsReleasedThenTaggedForNewTenant(t *testing.T) {
	dyn := newFakeDynClient()
	putTenant(t, dyn, "a", map[string]interface{}{"namespaces": []interface{}{"team-a"}}, nil)
	var attached, steps []string
	m := assignMock(&attached)
	m.DetachTenantTagFn = func(_ context.Context, crn, tenant string) error {
		steps = append(steps, "detach "+crn+" "+tenant)
		return nil
	}
	inner := m.AttachTagsFn
	m.AttachTagsFn = func(ctx context.Context, crn string, tags []string) error {
		steps = append(steps, "attach")
		return inner(ctx, crn, tags)
	}
	rec := serveTenants(NewTenantHandler(m, dyn, testVPC, "abc"), http.MethodPost, "/api/v1/tenants/a/assign", `{"kind":"floatingIP","id":"f-gone"}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("got %d: %s", rec.Code, rec.Body)
	}
	if strings.Join(steps, "|") != "detach crn:gone gone|attach" || len(attached) != 1 || attached[0] != "crn:gone rovs-tenant:a" {
		t.Fatalf("steps %v, attaches %v", steps, attached)
	}
}

func TestAssign_LiveTenantsAddressIsNeverDetached(t *testing.T) {
	dyn := newFakeDynClient()
	putTenant(t, dyn, "a", map[string]interface{}{"namespaces": []interface{}{"team-a"}}, nil)
	putTenant(t, dyn, "b", map[string]interface{}{"namespaces": []interface{}{"team-b"}}, nil)
	var attached []string
	m := assignMock(&attached)
	rec := serveTenants(NewTenantHandler(m, dyn, testVPC, "abc"), http.MethodPost, "/api/v1/tenants/b/assign", `{"kind":"floatingIP","id":"f-mine"}`)
	if rec.Code != http.StatusConflict || m.CallCount("DetachTenantTag") != 0 || len(attached) != 0 {
		t.Fatalf("got %d, detaches %d, attaches %v", rec.Code, m.CallCount("DetachTenantTag"), attached)
	}
}

func TestAssign_DetachFailureLeavesAddressUntouched(t *testing.T) {
	dyn := newFakeDynClient()
	putTenant(t, dyn, "a", map[string]interface{}{"namespaces": []interface{}{"team-a"}}, nil)
	var attached []string
	m := assignMock(&attached)
	m.DetachTenantTagFn = func(context.Context, string, string) error { return context.DeadlineExceeded }
	rec := serveTenants(NewTenantHandler(m, dyn, testVPC, "abc"), http.MethodPost, "/api/v1/tenants/a/assign", `{"kind":"floatingIP","id":"f-gone"}`)
	if rec.Code != http.StatusBadGateway || len(attached) != 0 {
		t.Fatalf("got %d, attaches %v", rec.Code, attached)
	}
}

func tenantChoiceSetup(t *testing.T, conflict bool) *fakeDynamic {
	t.Helper()
	dyn := newFakeDynClient()
	var status map[string]interface{}
	if conflict {
		status = map[string]interface{}{"conditions": []interface{}{map[string]interface{}{"type": "Conflict", "status": "True", "reason": "Conflict", "message": "namespace in two tenants"}}}
	}
	putTenant(t, dyn, "a", map[string]interface{}{"namespaces": []interface{}{"team-a"}}, status)
	return dyn
}

func TestCreateFIP_WithTenantTagsBoth(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.CreateFloatingIPFn = func(context.Context, vpc.CreateFloatingIPOptions) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "f1", CRN: "crn:f1"}, nil
	}
	var calls [][]string
	mock.AttachTagsFn = func(_ context.Context, _ string, tags []string) error { calls = append(calls, tags); return nil }
	h := NewFloatingIPHandler(mock, testVPC, "abc").WithTenants(tenantChoiceSetup(t, false))
	rec := do(h.CreateFloatingIP, http.MethodPost, "/api/v1/floating-ips", `{"name":"mine","zone":"z","tenant":"a"}`)
	want := append(vpc.BuildTags("abc", "fip", "", ""), "rovs-tenant:a")
	if rec.Code != http.StatusCreated || len(calls) != 1 || strings.Join(calls[0], ",") != strings.Join(want, ",") {
		t.Fatalf("got %d, tag calls %v; want one call with %v", rec.Code, calls, want)
	}
}

func TestCreateFIP_UnknownOrConflictedTenant400(t *testing.T) {
	for name, dyn := range map[string]*fakeDynamic{"unknown": newFakeDynClient(), "conflict": tenantChoiceSetup(t, true)} {
		mock := vpc.NewMockClient()
		h := NewFloatingIPHandler(mock, testVPC, "abc").WithTenants(dyn)
		rec := do(h.CreateFloatingIP, http.MethodPost, "/api/v1/floating-ips", `{"name":"mine","zone":"z","tenant":"a"}`)
		if rec.Code != http.StatusBadRequest || mock.CallCount("CreateFloatingIP") != 0 {
			t.Errorf("%s: got %d, creates %d; want 400 and no create", name, rec.Code, mock.CallCount("CreateFloatingIP"))
		}
	}
}

func TestCreateFIP_TenantWithoutLookupIs400(t *testing.T) {
	mock := vpc.NewMockClient()
	rec := do(NewFloatingIPHandler(mock, testVPC, "abc").CreateFloatingIP, http.MethodPost, "/api/v1/floating-ips", `{"name":"mine","zone":"z","tenant":"a"}`)
	if rec.Code != http.StatusBadRequest || mock.CallCount("CreateFloatingIP") != 0 {
		t.Fatalf("got %d; a tenant that cannot be checked is refused, not ignored", rec.Code)
	}
}

func TestCreatePAR_WithTenantTagsBoth(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.CreatePublicAddressRangeFn = func(context.Context, vpc.CreatePublicAddressRangeOptions) (*vpc.PublicAddressRange, error) {
		return &vpc.PublicAddressRange{ID: "p1", CRN: "crn:p1"}, nil
	}
	var calls [][]string
	mock.AttachTagsFn = func(_ context.Context, _ string, tags []string) error { calls = append(calls, tags); return nil }
	rec := do(NewPARHandler(mock, tenantChoiceSetup(t, false), testVPC, "abc").CreatePAR, http.MethodPost, "/api/v1/pars", `{"name":"mine","zone":"z","prefixLength":32,"tenant":"a"}`)
	want := append(vpc.BuildTags("abc", "par", "", ""), "rovs-tenant:a")
	if rec.Code != http.StatusCreated || len(calls) != 1 || strings.Join(calls[0], ",") != strings.Join(want, ",") {
		t.Fatalf("got %d, tag calls %v; want one call with %v", rec.Code, calls, want)
	}
}

func TestCreatePAR_UnknownTenant400(t *testing.T) {
	mock := vpc.NewMockClient()
	rec := do(NewPARHandler(mock, newFakeDynClient(), testVPC, "abc").CreatePAR, http.MethodPost, "/api/v1/pars", `{"name":"mine","zone":"z","prefixLength":32,"tenant":"a"}`)
	if rec.Code != http.StatusBadRequest || mock.CallCount("CreatePublicAddressRange") != 0 {
		t.Fatalf("got %d, creates %d", rec.Code, mock.CallCount("CreatePublicAddressRange"))
	}
}
