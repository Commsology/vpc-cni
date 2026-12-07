package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func TestListNetworkACLs(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.ListNetworkACLsFn = func(ctx context.Context, vpcID string) ([]vpc.NetworkACL, error) {
		return []vpc.NetworkACL{
			{ID: "acl-1", Name: "test-acl", VPCID: "vpc-1"},
			{ID: "acl-2", Name: "test-acl-2", VPCID: "vpc-1"},
		}, nil
	}

	h := NewNetworkACLHandler(mock, "")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/network-acls", nil)
	h.ListNetworkACLs(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected %d, got %d", http.StatusOK, rec.Code)
	}
	var resp []map[string]interface{}
	decodeJSON(t, rec, &resp)
	if len(resp) != 2 {
		t.Fatalf("expected 2 ACLs, got %d", len(resp))
	}
}

func TestListNetworkACLs_UsesConfiguredVPC(t *testing.T) {
	mock := vpc.NewMockClient()
	var capturedVPCID string
	mock.ListNetworkACLsFn = func(ctx context.Context, vpcID string) ([]vpc.NetworkACL, error) {
		capturedVPCID = vpcID
		return nil, nil
	}

	h := NewNetworkACLHandler(mock, "vpc-456")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/network-acls?vpc_id=vpc-other", nil)
	h.ListNetworkACLs(rec, req)

	if capturedVPCID != "vpc-456" {
		t.Errorf("expected vpc_id filter 'vpc-456', got %q", capturedVPCID)
	}
}

func TestListNetworkACLs_Error(t *testing.T) {
	mock := vpc.NewMockClient()
	h := NewNetworkACLHandler(mock, "")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/network-acls", nil)
	h.ListNetworkACLs(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("expected %d, got %d", http.StatusInternalServerError, rec.Code)
	}
}

func TestGetNetworkACL(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.GetNetworkACLFn = func(ctx context.Context, aclID string) (*vpc.NetworkACL, error) {
		return &vpc.NetworkACL{
			ID:    aclID,
			Name:  "my-acl",
			VPCID: "vpc-1",
			Rules: []vpc.NetworkACLRule{
				{
					ID:          "rule-1",
					Name:        "allow-inbound",
					Direction:   "inbound",
					Action:      "allow",
					Protocol:    "tcp",
					Source:      "0.0.0.0/0",
					Destination: "10.0.0.0/8",
					PortMin:     int64Ptr(80),
					PortMax:     int64Ptr(80),
				},
			},
		}, nil
	}

	h := NewNetworkACLHandler(mock, "vpc-1")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/network-acls/acl-1", nil)
	h.GetNetworkACL(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected %d, got %d", http.StatusOK, rec.Code)
	}
	var resp map[string]interface{}
	decodeJSON(t, rec, &resp)
	if resp["id"] != "acl-1" {
		t.Errorf("expected id 'acl-1', got %v", resp["id"])
	}
	rules := resp["rules"].([]interface{})
	if len(rules) != 1 {
		t.Errorf("expected 1 rule, got %d", len(rules))
	}
}

func TestGetNetworkACL_NotFound(t *testing.T) {
	mock := vpc.NewMockClient()
	h := NewNetworkACLHandler(mock, "")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/network-acls/not-exist", nil)
	h.GetNetworkACL(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("expected %d, got %d", http.StatusNotFound, rec.Code)
	}
}
