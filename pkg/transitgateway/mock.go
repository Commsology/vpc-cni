package transitgateway

import (
	"context"
	"fmt"
	"sync"
)

// MockClient is a Client for tests. A method with no Fn set returns an
// error. Calls records the writes, for example
// "CreatePrefixFilter c1 10.254.10.0/24 deny before=f0".
type MockClient struct {
	GetGatewayFn         func(ctx context.Context, gwID string) (*Gateway, error)
	GetConnectionFn      func(ctx context.Context, gwID, connID string) (*Connection, error)
	ListPrefixFiltersFn  func(ctx context.Context, gwID, connID string) ([]PrefixFilter, error)
	CreatePrefixFilterFn func(ctx context.Context, gwID, connID string, f PrefixFilter, before string) (*PrefixFilter, error)
	DeletePrefixFilterFn func(ctx context.Context, gwID, connID, filterID string) error
	CreateRouteReportFn  func(ctx context.Context, gwID string) (*RouteReport, error)
	GetRouteReportFn     func(ctx context.Context, gwID, reportID string) (*RouteReport, error)

	mu    sync.Mutex
	Calls []string
}

func (m *MockClient) record(format string, args ...any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.Calls = append(m.Calls, fmt.Sprintf(format, args...))
}

func notSet(name string) error { return fmt.Errorf("%s not configured in mock", name) }

func (m *MockClient) GetGateway(ctx context.Context, gwID string) (*Gateway, error) {
	if m.GetGatewayFn == nil {
		return nil, notSet("GetGateway")
	}
	return m.GetGatewayFn(ctx, gwID)
}

func (m *MockClient) GetConnection(ctx context.Context, gwID, connID string) (*Connection, error) {
	if m.GetConnectionFn == nil {
		return nil, notSet("GetConnection")
	}
	return m.GetConnectionFn(ctx, gwID, connID)
}

func (m *MockClient) ListPrefixFilters(ctx context.Context, gwID, connID string) ([]PrefixFilter, error) {
	if m.ListPrefixFiltersFn == nil {
		return nil, notSet("ListPrefixFilters")
	}
	return m.ListPrefixFiltersFn(ctx, gwID, connID)
}

func (m *MockClient) CreatePrefixFilter(ctx context.Context, gwID, connID string, f PrefixFilter, before string) (*PrefixFilter, error) {
	m.record("CreatePrefixFilter %s %s %s before=%s", connID, f.Prefix, f.Action, before)
	if m.CreatePrefixFilterFn == nil {
		return nil, notSet("CreatePrefixFilter")
	}
	return m.CreatePrefixFilterFn(ctx, gwID, connID, f, before)
}

func (m *MockClient) DeletePrefixFilter(ctx context.Context, gwID, connID, filterID string) error {
	m.record("DeletePrefixFilter %s %s", connID, filterID)
	if m.DeletePrefixFilterFn == nil {
		return notSet("DeletePrefixFilter")
	}
	return m.DeletePrefixFilterFn(ctx, gwID, connID, filterID)
}

func (m *MockClient) CreateRouteReport(ctx context.Context, gwID string) (*RouteReport, error) {
	m.record("CreateRouteReport")
	if m.CreateRouteReportFn == nil {
		return nil, notSet("CreateRouteReport")
	}
	return m.CreateRouteReportFn(ctx, gwID)
}

func (m *MockClient) GetRouteReport(ctx context.Context, gwID, reportID string) (*RouteReport, error) {
	if m.GetRouteReportFn == nil {
		return nil, notSet("GetRouteReport")
	}
	return m.GetRouteReportFn(ctx, gwID, reportID)
}
