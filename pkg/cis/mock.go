package cis

import (
	"context"
	"fmt"
)

// MockClient is a Client for tests. Calls records each call.
type MockClient struct {
	ListDNSRecordsFn  func(ctx context.Context, crn, zoneID, name, recordType string) ([]Record, error)
	UpdateDNSRecordFn func(ctx context.Context, crn, zoneID string, r Record) (*Record, error)
	Calls             []string
}

func (m *MockClient) ListDNSRecords(ctx context.Context, crn, zoneID, name, recordType string) ([]Record, error) {
	m.Calls = append(m.Calls, fmt.Sprintf("ListDNSRecords %s %s", name, recordType))
	if m.ListDNSRecordsFn == nil {
		return nil, nil
	}
	return m.ListDNSRecordsFn(ctx, crn, zoneID, name, recordType)
}

func (m *MockClient) UpdateDNSRecord(ctx context.Context, crn, zoneID string, r Record) (*Record, error) {
	m.Calls = append(m.Calls, fmt.Sprintf("UpdateDNSRecord %s %s %s %d", r.Name, r.Type, r.Content, r.TTL))
	if m.UpdateDNSRecordFn == nil {
		return &r, nil
	}
	return m.UpdateDNSRecordFn(ctx, crn, zoneID, r)
}
