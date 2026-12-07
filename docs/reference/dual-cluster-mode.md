# Choose ROVS or RYO mode for the VPC CNI operator

The VPC CNI runs in ROVS or RYO mode. The mode decides how virtual network interfaces reach bare metal workers. This page compares the two modes.

![Diagram: In ROVS mode the operator makes the VNI through the VPC API in your account and attaches it to the worker in IBM's account through the containers API. In RYO mode the operator makes the VNI and a VLAN attachment through the VPC API, and the VLAN attachment connects it to your bare metal server.](../images/dual-cluster-mode.drawio.svg)

[Download the diagram](../images/dual-cluster-mode.drawio.svg) to open and edit it in draw.io. Bold: what differs between the modes.

1. ROVS mode: the operator never calls a VPC VLAN-attachment API
2. The VNI is made in your VPC account in both modes
3. The VLAN is a field of the containers-API attachment
4. RYO mode: the operator controls all VPC resources
5. The operator creates a VLAN attachment on each bare metal node

## Terms used in this page

- **ROVS**: Red Hat OpenShift Virtualization Service on IBM Cloud, a managed cluster. Its workers live in IBM's account. The operator mode value is `rovs`.
- **RYO**: roll your own, a cluster you own in your own VPC account. The operator mode value is `unmanaged`, and it is the default.
- **VNI**: virtual network interface, the VPC resource that holds a MAC address, a reserved IP and security groups.
- **VLAN attachment**: the VPC resource that connects a VLAN on a bare metal server to a VPC subnet.
- **Containers API**: the IBM Cloud Kubernetes Service GraphQL API at `containers.cloud.ibm.com/graphql`. On ROVS the operator calls it to attach a VNI to a worker. The operator authenticates with an IAM bearer token made from its API key.
- **Finalizer**: a marker on a Kubernetes object that blocks its deletion until the operator has cleaned up.
- **Cross-account attachment**: binding a VNI that lives in your VPC account to a worker that lives in IBM's account.

## Mode overview

You set the mode with the `CLUSTER_MODE` environment variable. In Helm it is the `clusterMode` value, which defaults to `unmanaged`.

| Aspect | ROVS mode (`rovs`) | RYO mode (`unmanaged`) |
|---|---|---|
| Where the VNI is created | Your VPC account, by the operator through the VPC API | Your VPC account, by the operator through the VPC API |
| How the VNI reaches a worker | The operator attaches it through the containers API (cross-account attachment) | The operator creates a VLAN attachment through the VPC API |
| VLAN attachment resource | None. The VLAN is a field of the containers API attachment | Created and deleted by the operator through the VPC API |
| `VLANAttachment` reconciler | Does nothing except report `Synced` | Full lifecycle |
| Node reconciler | Does nothing: there are no VPC VLAN attachments to manage | Creates VLAN attachments for new bare metal nodes |
| Subnets, floating IPs, gateways | Operator, through the VPC API in your account | Operator, through the VPC API in your account |
| Security groups and ACLs | Operator attaches them. You manage the rules | Operator attaches them. You manage the rules |
| Finalizers | VNI only: detach before delete | VNI, VLAN attachment, subnet and floating IP |
| API key | Required | Required |
| IAM roles | Viewer on the resource group, the `containers-kubernetes` Operator role, and a custom role for VNI advanced network settings. See step 3 of [Prepare a ROVS cluster for the VPC CNI operator](../tutorials/rovs/00-prerequisites.md). The roles `VPC Editor` and `IP Spoofing Operator` do not cover virtual network interfaces | The RYO tutorials list no IAM roles. The operator makes the same VPC API calls, so the VPC permissions of step 3a and 3c on that page apply to them |

## ROVS mode

In ROVS mode (`CLUSTER_MODE=rovs`) the workers live in IBM's account, so the provider ID of a worker does not name a VPC bare metal server. Any VPC VLAN-attachment call for it fails with "bare metal server with the specified ID cannot be found". So the operator never makes one. The VLAN travels with the VNI attachment instead.

The operator:

- Creates VPC subnets, floating IPs and gateways through the VPC API, as in RYO mode.
- Creates the VNI in your VPC account through the VPC API.
- Attaches the VNI to a worker through the containers API, as a floating attachment (scoped to the cluster) or pinned to one worker. A gateway uplink is pinned to the node that runs the router pod, because a floating attachment may resolve to a different worker.
- On delete, detaches the VNI through the containers API first, then deletes it through the VPC API. The finalizer `vpc.rovs.ibm.com/vni-protection` enforces this order.
- Adds no finalizer to a `VLANAttachment`. If one is left from an earlier RYO reconcile, the operator removes `vpc.rovs.ibm.com/vlan-protection` when the object is deleted.
- Does not create VLAN attachments for LocalNet CUDNs or UDNs.

The containers API client (`pkg/rovs/`) offers these calls:

| Call | Purpose |
|---|---|
| `IsAvailable` | Probe: runs a list query and reports `true` if no error comes back |
| `ListAttachments` | All VNI attachments for a cluster |
| `ListAttachmentsByWorker` | All VNI attachments for one worker |
| `AttachVNI` | Bind a VPC VNI to a cluster or a worker |
| `DetachVNI` | Remove a VNI binding |

If no containers API endpoint is configured, a stub client stands in. It fails every call with `ErrROVSAPINotAvailable`.

## RYO mode

In RYO mode (`CLUSTER_MODE=unmanaged`) the operator controls all VPC resources:

- Creates VNIs through `POST /v1/virtual_network_interfaces`.
- Creates VLAN attachments through `POST /v1/bare_metal_servers/{id}/network_attachments`. It sets `interface_type` to `vlan` and `allow_to_float` to true.
- Deletes these resources through the matching VPC API endpoints.
- Uses finalizers so no resource is orphaned.

Use RYO mode for:

- Self-managed OpenShift clusters on IBM Cloud VPC.
- Development and test environments.

## What the console shows

The BFF endpoint `/api/v1/cluster-info` returns the mode and a set of feature flags to the console plugin. The current code sets every management flag to true in both modes, so the console shows the same create and delete actions on both. The response also carries `sriovAvailable` (true when the SR-IOV operator's API group exists) and `networkGatewayMetrics` (true when a Thanos client is configured).

## Set the mode

### With Helm

```bash
# RYO mode (default)
helm upgrade --install rovs-vpc-cni-lite \
  deploy/helm/rovs-vpc-cni-lite \
  --set clusterMode=unmanaged

# ROVS mode
helm upgrade --install rovs-vpc-cni-lite \
  deploy/helm/rovs-vpc-cni-lite \
  --set clusterMode=rovs
```

The chart passes the value to the operator, the BFF and the scheduled-trace jobs.

### With an environment variable

The operator manager reads `CLUSTER_MODE` directly:

```yaml
env:
- name: CLUSTER_MODE
  value: "unmanaged"
```

Any value other than `rovs` selects RYO mode.

## Change the mode of a running cluster

Changing the mode after the first deployment changes which component owns the VNI and VLAN attachment lifecycle. To change it:

1. Delete all VMs, so their VNIs are cleaned up.
2. Delete all CUDNs, so their VLAN attachments are cleaned up.
3. Update the Helm value and upgrade.
4. Recreate the CUDNs and VMs.

## Where these come from

- `pkg/rovs/client.go` in the source files of this series.
- `pkg/controller/vni/reconciler.go`, `pkg/controller/vlanattachment/reconciler.go`, `pkg/controller/cudn/reconciler.go` and `pkg/controller/node/reconciler.go`: the per-mode behaviour.
- `cmd/bff/internal/handler/router.go`: the cluster-info response.

## Next steps

- [Understand the VPC CNI operator and its architecture](overview.md): the system-level view.
- [Understand how the VPC CNI operator reconcilers work](operator-internals.md): the reconcilers in detail.
