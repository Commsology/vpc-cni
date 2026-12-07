package handler

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

func fakeGateways(t *testing.T, objs ...*unstructured.Unstructured) *fakeDynamic {
	t.Helper()
	c := newFakeDynamicClient()
	for _, o := range objs {
		if _, err := c.Resource(vpcNetworkGatewayGVR).Namespace(o.GetNamespace()).Create(context.Background(), o, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func gatewayObj(ns, name string, content map[string]interface{}) *unstructured.Unstructured {
	obj := map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
		"kind":       "VPCNetworkGateway",
		"metadata":   map[string]interface{}{"name": name, "namespace": ns},
	}
	for k, v := range content {
		obj[k] = v
	}
	return &unstructured.Unstructured{Object: obj}
}

func parMock(par *vpc.PublicAddressRange) (*vpc.MockClient, *[]string) {
	mock := vpc.NewMockClient()
	mock.GetPublicAddressRangeFn = func(context.Context, string) (*vpc.PublicAddressRange, error) { return par, nil }
	deleted := &[]string{}
	mock.DeletePublicAddressRangeFn = func(_ context.Context, id string) error {
		*deleted = append(*deleted, id)
		return nil
	}
	return mock, deleted
}

func TestCreatePAR_TagsWithClusterAndType(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.CreatePublicAddressRangeFn = func(context.Context, vpc.CreatePublicAddressRangeOptions) (*vpc.PublicAddressRange, error) {
		return &vpc.PublicAddressRange{ID: "p1", CRN: "crn:p1"}, nil
	}
	var gotCRN string
	var gotTags []string
	mock.AttachTagsFn = func(_ context.Context, crn string, tags []string) error {
		gotCRN, gotTags = crn, tags
		return nil
	}
	rec := do(NewPARHandler(mock, nil, testVPC, "abc").CreatePAR, http.MethodPost, "/api/v1/pars", `{"name":"mine","zone":"z","prefixLength":32}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	if gotCRN != "crn:p1" || !reflect.DeepEqual(gotTags, vpc.BuildTags("abc", "par", "", "")) {
		t.Fatalf("tagged %q with %v", gotCRN, gotTags)
	}
}

func TestCreatePAR_TagFailureDeletes(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.CreatePublicAddressRangeFn = func(context.Context, vpc.CreatePublicAddressRangeOptions) (*vpc.PublicAddressRange, error) {
		return &vpc.PublicAddressRange{ID: "p1", CRN: "crn:p1"}, nil
	}
	mock.AttachTagsFn = func(context.Context, string, []string) error { return errors.New("tag boom") }
	var deleted string
	mock.DeletePublicAddressRangeFn = func(_ context.Context, id string) error {
		deleted = id
		return nil
	}
	rec := do(NewPARHandler(mock, nil, testVPC, "abc").CreatePAR, http.MethodPost, "/api/v1/pars", `{"name":"mine","zone":"z","prefixLength":32}`)
	if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "failed to tag public address range; it was deleted") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	if deleted != "p1" {
		t.Fatalf("DeletePublicAddressRange got %q, want p1", deleted)
	}
}

func TestDeletePAR_NotOursIs404(t *testing.T) {
	mock, deleted := parMock(&vpc.PublicAddressRange{ID: "p1", Name: "theirs", CRN: "crn:p1", VPCID: testVPC})
	mock.ListAttachedTagsFn = func(context.Context, string) ([]string, error) { return nil, nil }
	rec := do(NewPARHandler(mock, fakeGateways(t), testVPC, "abc").DeletePAR, http.MethodDelete, "/api/v1/pars/p1", "")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), "public address range not found") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	if len(*deleted) != 0 {
		t.Fatal("range that is not ours must not be deleted")
	}
}

func TestDeletePAR_OursDeletes(t *testing.T) {
	mock, deleted := parMock(&vpc.PublicAddressRange{ID: "p1", Name: "mine", CRN: "crn:p1", VPCID: testVPC})
	mock.ListAttachedTagsFn = func(context.Context, string) ([]string, error) {
		return vpc.BuildTags("abc", "par", "", ""), nil
	}
	rec := do(NewPARHandler(mock, fakeGateways(t), testVPC, "abc").DeletePAR, http.MethodDelete, "/api/v1/pars/p1", "")
	if rec.Code != http.StatusOK || !reflect.DeepEqual(*deleted, []string{"p1"}) {
		t.Fatalf("got %d %s, deleted %v", rec.Code, rec.Body.String(), *deleted)
	}
}

func TestDeletePAR_GeneratedNameDeletes(t *testing.T) {
	mock, deleted := parMock(&vpc.PublicAddressRange{ID: "p1", Name: "rovs-abc-nrt-gw1-par", VPCID: testVPC})
	mock.ListAttachedTagsFn = func(context.Context, string) ([]string, error) {
		t.Error("generated name needs no tag read")
		return nil, nil
	}
	rec := do(NewPARHandler(mock, fakeGateways(t), testVPC, "abc").DeletePAR, http.MethodDelete, "/api/v1/pars/p1", "")
	if rec.Code != http.StatusOK || len(*deleted) != 1 {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestDeletePAR_InUseByGatewayIs409(t *testing.T) {
	cases := map[string]map[string]interface{}{
		"status": {"status": map[string]interface{}{"publicAddressRangeID": "p1"}},
		"spec": {"spec": map[string]interface{}{"uplink": map[string]interface{}{
			"publicAddressRange": map[string]interface{}{"id": "p1"}}}},
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			mock, deleted := parMock(&vpc.PublicAddressRange{ID: "p1", Name: "rovs-abc-x", VPCID: testVPC})
			dyn := fakeGateways(t, gatewayObj("nrt", "gw1", content))
			rec := do(NewPARHandler(mock, dyn, testVPC, "abc").DeletePAR, http.MethodDelete, "/api/v1/pars/p1", "")
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "PAR_IN_USE") ||
				!strings.Contains(rec.Body.String(), "public address range is in use by gateway nrt/gw1; delete the gateway first") {
				t.Fatalf("got %d %s", rec.Code, rec.Body.String())
			}
			if len(*deleted) != 0 {
				t.Fatal("range in use must not be deleted")
			}
		})
	}
}

func TestDeletePAR_GatewayListErrorIs502(t *testing.T) {
	mock, deleted := parMock(&vpc.PublicAddressRange{ID: "p1", Name: "rovs-abc-x", VPCID: testVPC})
	dyn := fakeGateways(t)
	dyn.PrependReactor("list", "vpcnetworkgateways", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("list boom")
	})
	rec := do(NewPARHandler(mock, dyn, testVPC, "abc").DeletePAR, http.MethodDelete, "/api/v1/pars/p1", "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	if len(*deleted) != 0 {
		t.Fatal("range must not be deleted when gateways cannot be listed")
	}
}
