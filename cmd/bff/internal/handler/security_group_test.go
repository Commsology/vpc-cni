package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func TestListSecurityGroups(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.ListSecurityGroupsFn = func(ctx context.Context, vpcID string) ([]vpc.SecurityGroup, error) {
		return []vpc.SecurityGroup{
			{ID: "sg-1", Name: "test-sg", VPCID: "vpc-1", Description: "Test SG"},
			{ID: "sg-2", Name: "test-sg-2", VPCID: "vpc-1"},
		}, nil
	}

	h := NewSecurityGroupHandler(mock, "")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/security-groups", nil)
	h.ListSecurityGroups(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected %d, got %d", http.StatusOK, rec.Code)
	}
	var resp []map[string]interface{}
	decodeJSON(t, rec, &resp)
	if len(resp) != 2 {
		t.Fatalf("expected 2 security groups, got %d", len(resp))
	}
	if resp[0]["id"] != "sg-1" {
		t.Errorf("expected id 'sg-1', got %v", resp[0]["id"])
	}
}

func TestListSecurityGroups_UsesConfiguredVPC(t *testing.T) {
	mock := vpc.NewMockClient()
	var capturedVPCID string
	mock.ListSecurityGroupsFn = func(ctx context.Context, vpcID string) ([]vpc.SecurityGroup, error) {
		capturedVPCID = vpcID
		return nil, nil
	}

	h := NewSecurityGroupHandler(mock, "vpc-123")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/security-groups?vpc_id=vpc-other", nil)
	h.ListSecurityGroups(rec, req)

	if capturedVPCID != "vpc-123" {
		t.Errorf("expected vpc_id filter 'vpc-123', got %q", capturedVPCID)
	}
}

func TestListSecurityGroups_Error(t *testing.T) {
	mock := vpc.NewMockClient()
	// Not configured — will return error

	h := NewSecurityGroupHandler(mock, "")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/security-groups", nil)
	h.ListSecurityGroups(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Errorf("expected %d, got %d", http.StatusInternalServerError, rec.Code)
	}
}

func TestGetSecurityGroup(t *testing.T) {
	mock := vpc.NewMockClient()
	mock.GetSecurityGroupFn = func(ctx context.Context, sgID string) (*vpc.SecurityGroup, error) {
		return &vpc.SecurityGroup{
			ID:    sgID,
			Name:  "my-sg",
			VPCID: "vpc-1",
			Rules: []vpc.SecurityGroupRule{
				{
					ID:        "rule-1",
					Direction: "inbound",
					Protocol:  "tcp",
					PortMin:   int64Ptr(80),
					PortMax:   int64Ptr(80),
					Remote:    vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"},
				},
			},
		}, nil
	}

	h := NewSecurityGroupHandler(mock, "vpc-1")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/security-groups/sg-1", nil)
	h.GetSecurityGroup(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected %d, got %d", http.StatusOK, rec.Code)
	}
	var resp map[string]interface{}
	decodeJSON(t, rec, &resp)
	if resp["id"] != "sg-1" {
		t.Errorf("expected id 'sg-1', got %v", resp["id"])
	}
	rules := resp["rules"].([]interface{})
	if len(rules) != 1 {
		t.Errorf("expected 1 rule, got %d", len(rules))
	}
}

func TestGetSecurityGroup_NotFound(t *testing.T) {
	mock := vpc.NewMockClient()
	h := NewSecurityGroupHandler(mock, "")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/security-groups/not-exist", nil)
	h.GetSecurityGroup(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("expected %d, got %d", http.StatusNotFound, rec.Code)
	}
}

func int64Ptr(v int64) *int64 {
	return &v
}
