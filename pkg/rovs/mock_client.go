package rovs

import (
	"context"
	"sync"
)

// Compile-time assertion to ensure MockROVSClient implements ROVSClient.
var _ ROVSClient = (*MockROVSClient)(nil)

// MockROVSClient is a configurable test double for ROVSClient.
type MockROVSClient struct {
	ListAttachmentsFn         func(ctx context.Context, clusterID string) ([]NetworkAttachment, error)
	ListAttachmentsByWorkerFn func(ctx context.Context, workerID string) ([]NetworkAttachment, error)
	AttachVNIFn               func(ctx context.Context, opts AttachOptions) (*NetworkAttachment, error)
	DetachVNIFn               func(ctx context.Context, opts DetachOptions) error
	IsAvailableFn             func(ctx context.Context) bool

	mu    sync.Mutex
	calls map[string]int
}

// NewMockROVSClient creates a MockROVSClient with default behaviour.
// IsAvailable returns true by default; all other methods return zero-value
// results with nil error unless an Fn field is set.
func NewMockROVSClient() *MockROVSClient {
	return &MockROVSClient{calls: map[string]int{}}
}

func (m *MockROVSClient) trackCall(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.calls == nil {
		m.calls = map[string]int{}
	}
	m.calls[name]++
}

// CallCount returns how many times the named method was invoked.
func (m *MockROVSClient) CallCount(method string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.calls[method]
}

// ── Attachment model methods ──

func (m *MockROVSClient) ListAttachments(ctx context.Context, clusterID string) ([]NetworkAttachment, error) {
	m.trackCall("ListAttachments")
	if m.ListAttachmentsFn != nil {
		return m.ListAttachmentsFn(ctx, clusterID)
	}
	return nil, nil
}
func (m *MockROVSClient) ListAttachmentsByWorker(ctx context.Context, workerID string) ([]NetworkAttachment, error) {
	m.trackCall("ListAttachmentsByWorker")
	if m.ListAttachmentsByWorkerFn != nil {
		return m.ListAttachmentsByWorkerFn(ctx, workerID)
	}
	return nil, nil
}
func (m *MockROVSClient) AttachVNI(ctx context.Context, opts AttachOptions) (*NetworkAttachment, error) {
	m.trackCall("AttachVNI")
	if m.AttachVNIFn != nil {
		return m.AttachVNIFn(ctx, opts)
	}
	return &NetworkAttachment{VNIID: opts.VNIID, VLANID: opts.VLANID, CanFloat: opts.ClusterID != ""}, nil
}
func (m *MockROVSClient) DetachVNI(ctx context.Context, opts DetachOptions) error {
	m.trackCall("DetachVNI")
	if m.DetachVNIFn != nil {
		return m.DetachVNIFn(ctx, opts)
	}
	return nil
}
func (m *MockROVSClient) IsAvailable(ctx context.Context) bool {
	m.trackCall("IsAvailable")
	if m.IsAvailableFn != nil {
		return m.IsAvailableFn(ctx)
	}
	return true
}

