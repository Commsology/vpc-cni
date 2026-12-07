# ROVS Containers API Contract for VNI Attachment Management

This document describes the implemented API contract for attaching and detaching
Virtual Network Interfaces (VNIs) on ROVS bare metal clusters. The
transport is the IBM Cloud containers GraphQL API; the Go client is split across
`pkg/rovs/client.go` (interface + types) and `pkg/rovs/graphql_client.go`
(HTTP/GraphQL implementation).

## Key Design Point: ROVS Does NOT Create VNIs

On ROVS clusters the operator **creates the VNI in the customer's VPC
account** via `vpc.Client.CreateVNI()` exactly as in RYO mode. What differs is
the attachment step: instead of calling `vpc.Client.CreateVLANAttachment()` to
create a standalone VPC VLAN-attachment resource, the operator calls
`ROVSClient.AttachVNI()` through the containers GraphQL API to bind that VNI to
a cluster worker. The VLAN ID is a field on the attachment — there is no
separate VPC VLAN-attachment resource in ROVS mode.

## Cluster Modes

The operator supports two modes via the `CLUSTER_MODE` environment variable:

| Mode | Value | VNI creation | Attachment creation | Client Used |
|------|-------|--------------|---------------------|-------------|
| ROVS | `"rovs"` | `vpc.Client` (customer account) | `ROVSClient` (containers GraphQL API) | Both |
| Unmanaged | `"unmanaged"` (default) | `vpc.Client` | `vpc.Client` (VPC VLAN attachment) | `vpc.Client` only |

## Transport

- **Endpoint**: `POST https://containers.cloud.ibm.com/graphql`
- **Auth**: IAM bearer token, obtained via `vpc.NewIAMTokenSource(VPC_API_KEY)`
  and passed as `Authorization: Bearer <token>`.
- **Content-Type**: `application/json`
- **Pagination**: cursor-based via `pageInfo { hasNextPage endCursor }` and
  `after`/`first` query variables (`first: 25` per page; the API refuses a query over 1000 nodes).

## ROVSClient Interface

Defined in `pkg/rovs/client.go`. The active (attachment-model) methods are:

### Active Methods

#### `IsAvailable(ctx context.Context) bool`

Lightweight availability probe. The GraphQL client implements this by executing a
`ListAttachments` query for the cluster and returning `true` if it succeeds.
Returns `false` on any error. Callers should avoid calling this on every
reconcile; back off and requeue every 5 minutes when `false`.

#### `ListAttachments(ctx context.Context, clusterID string) ([]NetworkAttachment, error)`

List all network attachments for a cluster. Passes the cluster ID as the GraphQL
`node(id: $id)` target and resolves as a `KubernetesCluster`. Results are
paginated internally; all pages are fetched before returning.

#### `ListAttachmentsByWorker(ctx context.Context, workerID string) ([]NetworkAttachment, error)`

List all network attachments for a specific bare metal worker. Same query as
`ListAttachments` but resolves `node(id: $id)` as a
`VPCBareMetalKubernetesNode`.

#### `AttachVNI(ctx context.Context, opts AttachOptions) (*NetworkAttachment, error)`

Attach a VNI to a cluster worker via the `addVirtualNetworkInterfaceToBareMetalNode`
mutation.

- **Floating (cluster-scoped)**: set `AttachOptions.ClusterID`; passes
  `cluster: <id>` in the mutation input; `CanFloat: true` in the result.
- **Pinned (worker-scoped)**: set `AttachOptions.WorkerID`; passes
  `worker: <id>` in the mutation input; `CanFloat: false` in the result.
- Exactly one of `ClusterID`/`WorkerID` must be set.

#### `DetachVNI(ctx context.Context, opts DetachOptions) error`

Detach a VNI via the `removeVirtualNetworkInterfaceFromNode` mutation. Set the
same scope (ClusterID or WorkerID) used at attach time.

### NetworkAttachment Type

```go
type NetworkAttachment struct {
    WorkerID    string // attachedTo.id
    VNIID       string // virtualNetworkInterface.externalID (the VPC VNI ID)
    Name        string // virtualNetworkInterface.name
    MACAddress  string
    PrimaryIPv4 string
    VLANID      int64
    CanFloat    bool   // true = floating (follows VM on live migration)
    AutoDelete  bool
}
```

### AttachOptions / DetachOptions Types

```go
type AttachOptions struct {
    ClusterID  string // set for floating attachment
    WorkerID   string // set for pinned attachment
    VNIID      string
    VLANID     int64
    AutoDelete bool
}

type DetachOptions struct {
    ClusterID string
    WorkerID  string
    VNIID     string
}
```

## GraphQL Operations

### Attach Mutation

```graphql
mutation($input: AddVirtualNetworkInterfaceToBareMetalNodeInput!) {
    addVirtualNetworkInterfaceToBareMetalNode(input: $input) {
        networkAttachment {
            attachedTo { id }
            virtualNetworkInterface { externalID name }
            ... on BareMetalNetworkAttachmentByVLAN { vlanID }
        }
    }
}
```

Input object keys:

| Key | Type | Required | Notes |
|-----|------|----------|-------|
| `virtualNetworkInterfaceID` | String | Yes | VPC VNI ID (customer account) |
| `vlanID` | Int | Yes | VLAN ID for the attachment |
| `cluster` | String | One of | Cluster ID — floating attachment |
| `worker` | String | One of | Worker ID — pinned attachment |
| `autoDelete` | Boolean | No | Omitted if false |

### Detach Mutation

```graphql
mutation($input: RemoveVirtualNetworkInterfaceFromNodeInput!) {
    removeVirtualNetworkInterfaceFromNode(input: $input) {
        cluster { id }
        node { id }
        virtualNetworkInterface { externalID name }
    }
}
```

Input object keys: `virtualNetworkInterfaceID` (required), plus either `cluster`
or `worker` (same scope used at attach time).

### List Query

```graphql
query($id: ID!, $after: String, $first: Int) {
    node(id: $id) {
        ... on KubernetesCluster {
            networkAttachments(after: $after, first: $first) { ...na }
        }
        ... on VPCBareMetalKubernetesNode {
            networkAttachments(after: $after, first: $first) { ...na }
        }
    }
}
fragment na on NetworkAttachmentConnection {
    pageInfo { hasNextPage endCursor }
    edges { node {
        attachedTo { id }
        virtualNetworkInterface {
            externalID name autoDelete macAddress primaryIPAddress
        }
        ... on BareMetalNetworkAttachmentByVLAN { vlanID canFloat }
    } }
}
```

## Authentication

IAM bearer token is obtained from the same `VPC_API_KEY` environment variable
used by the VPC client via `vpc.NewIAMTokenSource`. The `ROVSClientConfig.TokenSource`
field accepts a `func(ctx context.Context) (string, error)` so that `cmd/manager/main.go`
can wire in the shared token source. No separate credential is required.

## Integration Points in the Codebase

| File | Role |
|------|------|
| `pkg/rovs/client.go` | Interface, types, stub client, `NewStubClient()` |
| `pkg/rovs/graphql_client.go` | GraphQL implementation, `NewClient()` constructor |
| `pkg/rovs/mock_client.go` | Mock for unit tests |
| `pkg/controller/vni/reconciler.go` | ROVS mode: creates VNI via `vpc.Client`, then attaches via `ROVSClient.AttachVNI` |
| `pkg/controller/vlanattachment/reconciler.go` | ROVS mode: no-op (VLAN carried by VNI attachment) |
| `cmd/manager/main.go` | Reads `CLUSTER_MODE`, wires token source, creates `ROVSClient` |

## Activation Checklist

The GraphQL client (`graphql_client.go`) is the real implementation — no stub
replacement is needed. The remaining gaps:

- [ ] Add rate limiting if the containers API imposes limits (see `pkg/vpc/ratelimiter.go`
  as a pattern).
- [ ] Add Prometheus metrics for GraphQL call latency / error rate.
- [ ] Add alerts for sustained `IsAvailable` returning `false`.
- [ ] Verify pinned-attach input key (`worker`) and `autoDelete` field against
  an API trace (only the floating attach + detach were captured live).
