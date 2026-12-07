package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// fipListMock serves a list of floating IPs and tags: console-a carries the
// cluster tag, theirs carries none.
func fipListMock() *vpc.MockClient {
	mock := vpc.NewMockClient()
	mock.ListSubnetsFn = func(context.Context, string) ([]vpc.Subnet, error) {
		return []vpc.Subnet{{ID: "s1"}}, nil
	}
	mock.ListVNIsFn = func(context.Context) ([]vpc.VNI, error) {
		return []vpc.VNI{{ID: "v1", SubnetID: "s1"}}, nil
	}
	mock.ListFloatingIPsFn = func(context.Context) ([]vpc.FloatingIP, error) {
		return []vpc.FloatingIP{
			{ID: "f-theirs", Name: "theirs", CRN: "crn:theirs"},
			{ID: "f-console", Name: "console-a", CRN: "crn:console-a"},
			{ID: "f-gen", Name: "rovs-abc-fip-x", CRN: "crn:gen"},
			{ID: "f-bound", Name: "b1", CRN: "crn:b1", Target: "v1"},
			{ID: "f-other", Name: "other", CRN: "crn:other", Target: "v-other"},
		}, nil
	}
	mock.ListAttachedTagsFn = func(_ context.Context, crn string) ([]string, error) {
		if crn == "crn:console-a" {
			return []string{"rovs-cluster:abc"}, nil
		}
		return nil, nil
	}
	return mock
}

func TestListFloatingIPs_HidesUnboundNotOurs(t *testing.T) {
	rec := do(NewFloatingIPHandler(fipListMock(), testVPC, "abc").ListFloatingIPs, http.MethodGet, "/api/v1/floating-ips", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	var resp []model.FloatingIPResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range resp {
		names = append(names, f.Name)
	}
	if want := []string{"console-a", "rovs-abc-fip-x", "b1"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("got %v, want %v", names, want)
	}
}

func TestListFloatingIPs_ReadsTagsOnlyForUnboundCandidates(t *testing.T) {
	mock := fipListMock()
	do(NewFloatingIPHandler(mock, testVPC, "abc").ListFloatingIPs, http.MethodGet, "/api/v1/floating-ips", "")
	// theirs and console-a need a read; the generated name and bound ones do not.
	if got := mock.Calls["ListAttachedTags"]; got != 2 {
		t.Fatalf("ListAttachedTags calls: got %d, want 2 (one per unbound name without the generated prefix)", got)
	}
}

func TestListFloatingIPs_TagReadErrorIs502(t *testing.T) {
	mock := fipListMock()
	mock.ListAttachedTagsFn = func(context.Context, string) ([]string, error) { return nil, errors.New("boom") }
	rec := do(NewFloatingIPHandler(mock, testVPC, "abc").ListFloatingIPs, http.MethodGet, "/api/v1/floating-ips", "")
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "FILTER_FAILED") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestGetFloatingIP_UnboundNotOursIs404(t *testing.T) {
	mock := fakeVPCForFIP()
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "f1", CRN: "crn:f1", Name: "theirs"}, nil
	}
	rec := do(NewFloatingIPHandler(mock, testVPC, "abc").GetFloatingIP, http.MethodGet, "/api/v1/floating-ips/f1", "")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "floating IP not found") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestUpdateFloatingIP_BindUnboundNotOursIs404(t *testing.T) {
	mock := fakeVPCForFIP()
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "f1", CRN: "crn:f1", Name: "theirs"}, nil
	}
	rec := do(NewFloatingIPHandler(mock, testVPC, "abc").UpdateFloatingIP, http.MethodPatch, "/api/v1/floating-ips/f1", `{"target_id":"vni-ours"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
	if n := mock.Calls["UpdateFloatingIP"]; n != 0 {
		t.Fatalf("UpdateFloatingIP called %d times", n)
	}
}

func TestUpdateFloatingIP_BindOursOK(t *testing.T) {
	mock := fakeVPCForFIP()
	mock.GetFloatingIPFn = func(context.Context, string) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "f1", CRN: "crn:f1", Name: "rovs-abc-fip-x"}, nil
	}
	mock.UpdateFloatingIPFn = func(_ context.Context, _ string, o vpc.UpdateFloatingIPOptions) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "f1", Target: o.TargetID}, nil
	}
	rec := do(NewFloatingIPHandler(mock, testVPC, "abc").UpdateFloatingIP, http.MethodPatch, "/api/v1/floating-ips/f1", `{"target_id":"vni-ours"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", rec.Code)
	}
}

func TestCreateFloatingIP_TagsWithClusterAndType(t *testing.T) {
	mock := vpc.NewMockClient()
	var created vpc.CreateFloatingIPOptions
	mock.CreateFloatingIPFn = func(_ context.Context, o vpc.CreateFloatingIPOptions) (*vpc.FloatingIP, error) {
		created = o
		return &vpc.FloatingIP{ID: "f1", CRN: "crn:f1", Name: o.Name}, nil
	}
	var gotCRN string
	var gotTags []string
	mock.AttachTagsFn = func(_ context.Context, crn string, tags []string) error {
		gotCRN, gotTags = crn, tags
		return nil
	}
	rec := do(NewFloatingIPHandler(mock, testVPC, "abc").CreateFloatingIP, http.MethodPost, "/api/v1/floating-ips", `{"name":"mine","zone":"z"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	if created.ClusterID != "" {
		t.Errorf("create must not pass ClusterID (best-effort tag), got %q", created.ClusterID)
	}
	if gotCRN != "crn:f1" || !reflect.DeepEqual(gotTags, vpc.BuildTags("abc", "fip", "", "")) {
		t.Errorf("AttachTags got %q %v", gotCRN, gotTags)
	}
}

func TestCreateFloatingIP_TagFailureDeletes(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.CreateFloatingIPFn = func(_ context.Context, o vpc.CreateFloatingIPOptions) (*vpc.FloatingIP, error) {
		return &vpc.FloatingIP{ID: "f1", CRN: "crn:f1"}, nil
	}
	mock.AttachTagsFn = func(context.Context, string, []string) error { return errors.New("tag boom") }
	var deleted string
	mock.DeleteFloatingIPFn = func(_ context.Context, id string) error {
		deleted = id
		return nil
	}
	rec := do(NewFloatingIPHandler(mock, testVPC, "abc").CreateFloatingIP, http.MethodPost, "/api/v1/floating-ips", `{"name":"mine","zone":"z"}`)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "CREATE_FLOATING_IP_FAILED") ||
		!strings.Contains(rec.Body.String(), "failed to tag floating IP; it was deleted") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	if deleted != "f1" {
		t.Fatalf("DeleteFloatingIP got %q, want f1", deleted)
	}
}
