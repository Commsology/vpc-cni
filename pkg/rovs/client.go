// Package rovs provides an abstraction layer for ROVS-managed VPC resources.
//
// On ROVS clusters, VNIs are created in the customer VPC account via vpc.Client,
// then attached to cluster workers via the ROVSClient (containers GraphQL API).
// On unmanaged clusters, VPC VLAN-attachment resources are used instead and this
// package is not used.
package rovs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
)

// ErrROVSAPINotAvailable is returned by the stub client, which stands in when
// no ROVS API endpoint is configured. The real implementation is the GraphQL
// client in graphql_client.go.
var ErrROVSAPINotAvailable = errors.New("ROVS API for VNI/VLAN management is not yet available")

// ClusterMode indicates whether the operator is running on a ROVS-managed
// or unmanaged cluster. This determines which API path is used for VNIs
// and VLAN attachments.
type ClusterMode string

const (
	// ModeROVS indicates a ROVS-managed cluster where VNIs and VLAN
	// attachments are managed by the ROVS platform.
	ModeROVS ClusterMode = "rovs"

	// ModeUnmanaged indicates a non-ROVS cluster where VNIs and VLAN
	// attachments are managed directly via the VPC API.
	ModeUnmanaged ClusterMode = "unmanaged"
)

// ── Attachment model ──

// NetworkAttachment mirrors a ROVS containers-API network attachment: a VPC
// VNI bound to a cluster worker carrying a VLAN.
type NetworkAttachment struct {
	WorkerID    string // attachedTo.id (the ROVS worker the VNI landed on)
	VNIID       string // virtualNetworkInterface.externalID (the VPC VNI id)
	Name        string
	MACAddress  string
	PrimaryIPv4 string
	VLANID      int64
	CanFloat    bool // true => floating (cluster-scoped) attachment
	AutoDelete  bool
}

// AttachOptions parameterizes AttachVNI. Set ClusterID for a floating
// (cluster-scoped) attachment, or WorkerID to pin to a specific worker.
// Exactly one of ClusterID/WorkerID must be set.
type AttachOptions struct {
	ClusterID  string
	WorkerID   string
	VNIID      string
	VLANID     int64
	AutoDelete bool
}

// DetachOptions parameterizes DetachVNI. Set the same target scope
// (ClusterID or WorkerID) used at attach time.
type DetachOptions struct {
	ClusterID string
	WorkerID  string
	VNIID     string
}

// ROVSClient manages cross-account VNI attachments on ROVS clusters via
// the containers API. VNIs themselves are created in the customer VPC account
// via vpc.Client; this interface only attaches/detaches/lists them.
type ROVSClient interface {
	ListAttachments(ctx context.Context, clusterID string) ([]NetworkAttachment, error)
	ListAttachmentsByWorker(ctx context.Context, workerID string) ([]NetworkAttachment, error)
	AttachVNI(ctx context.Context, opts AttachOptions) (*NetworkAttachment, error)
	DetachVNI(ctx context.Context, opts DetachOptions) error
	IsAvailable(ctx context.Context) bool
}

// ROVSClientConfig configures the GraphQL client (see graphql_client.go).
type ROVSClientConfig struct {
	ClusterID   string
	Endpoint    string                                    // default https://containers.cloud.ibm.com/graphql
	TokenSource func(ctx context.Context) (string, error) // returns an IAM bearer token
	HTTPClient  *http.Client                              // optional; defaults to http.DefaultClient

	// Region is accepted for backward compatibility but unused by the GraphQL
	// client. Callers in cmd/manager/main.go set this field; it will be removed
	// when main.go is updated in a later task.
	Region string
}

// ── Stub implementation ──

type stubClient struct{ clusterID string }

// NewStubClient creates a ROVSClient stub that returns ErrROVSAPINotAvailable
// for all operations. Use this on ROVS clusters until the real API is ready.
func NewStubClient(clusterID string) ROVSClient { return &stubClient{clusterID: clusterID} }

// ── Attachment model methods ──

func (s *stubClient) ListAttachments(ctx context.Context, clusterID string) ([]NetworkAttachment, error) {
	return nil, fmt.Errorf("ListAttachments on cluster %s: %w", s.clusterID, ErrROVSAPINotAvailable)
}
func (s *stubClient) ListAttachmentsByWorker(ctx context.Context, workerID string) ([]NetworkAttachment, error) {
	return nil, fmt.Errorf("ListAttachmentsByWorker(%s) on cluster %s: %w", workerID, s.clusterID, ErrROVSAPINotAvailable)
}
func (s *stubClient) AttachVNI(ctx context.Context, opts AttachOptions) (*NetworkAttachment, error) {
	return nil, fmt.Errorf("AttachVNI(%s) on cluster %s: %w", opts.VNIID, s.clusterID, ErrROVSAPINotAvailable)
}
func (s *stubClient) DetachVNI(ctx context.Context, opts DetachOptions) error {
	return fmt.Errorf("DetachVNI(%s) on cluster %s: %w", opts.VNIID, s.clusterID, ErrROVSAPINotAvailable)
}
func (s *stubClient) IsAvailable(ctx context.Context) bool { return false }

