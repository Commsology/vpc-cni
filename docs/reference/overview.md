# Understand the VPC CNI operator and its architecture

The VPC CNI connects OpenShift Virtualization VMs to IBM Cloud VPC. This page covers its components, resources, design decisions and security.

![Diagram: In the OpenShift cluster, the console plugin passes requests from the OpenShift console to the BFF service, which reads the VPC API. The operator manager reads the custom resources, creates and deletes VPC resources through the VPC API, and creates router pods.](../images/overview.drawio.svg)

[Download the diagram](../images/overview.drawio.svg) to open and edit it in draw.io. Bold: components this page describes. Grey: resources you define.

1. One manager pod runs every reconciler
2. The BFF checks the token and gathers data for the console
3. The plugin adds VPC networking pages to the console
4. The router pod forwards traffic for a gateway

## Terms used in this page

- **Operator manager**: the single pod that runs all reconcilers. It uses the controller-runtime framework and leader election.
- **Reconciler**: a control loop that compares a resource's desired state with the real state and makes them match.
- **CUDN / UDN**: ClusterUserDefinedNetwork and UserDefinedNetwork, the OVN-Kubernetes network resources. The CUDN is cluster-scoped and the UDN is namespaced.
- **LocalNet**: an OVN-Kubernetes topology that bridges a VM network to a physical VLAN.
- **VNI**: virtual network interface, the VPC resource that holds a MAC address, a reserved IP and security groups.
- **VLAN attachment**: the VPC resource that connects a VLAN on a bare metal server to a VPC subnet.
- **Finalizer**: a marker on a Kubernetes object that blocks deletion until the operator has cleaned up.
- **BFF**: backend for frontend, a Go HTTP service that gathers VPC API and Kubernetes API data for the console plugin.
- **Console plugin**: an OpenShift Console dynamic plugin, built with TypeScript, React and PatternFly, that adds VPC networking pages to the console.
- **Multus**: the Kubernetes component that attaches extra network interfaces to a pod.
- **ROVS / RYO**: the two cluster modes. See [Choose ROVS or RYO mode for the VPC CNI operator](dual-cluster-mode.md).
- **Router pod**: a privileged pod that forwards traffic between workload networks and does NAT, DHCP and firewalling.

## What the operator is

The operator is a cut-down version of an earlier, larger operator. It covers three jobs:

1. Create the VPC subnet and VLAN attachments that LocalNet networks need.
2. Bridge the OVN overlay to physical VLANs with LocalNet topology.
3. Run network gateways: a combined gateway and router in one resource.

The reference pages state what the operator's code and custom resource definitions do.

## Components

### Operator manager

The core component is one Go binary, deployed as a pod with leader election. The chart default is two replicas on different workers, so failover keeps working when the leader's worker is lost. See [Understand failover for VPC CNI network gateways](../operations/gateway-failover.md). The manager runs these reconcilers and registers no admission webhook.

| Reconciler | Watches | Purpose |
|---|---|---|
| CUDN | `ClusterUserDefinedNetwork` | Creates a VPC subnet and VLAN attachments for each LocalNet CUDN. |
| UDN | `UserDefinedNetwork` | Namespaced counterpart of the CUDN reconciler, with the same logic. |
| Node | `Node` (bare metal) | Makes sure VLAN attachments exist on new bare metal nodes for every LocalNet network. |
| VPCSubnet | `VPCSubnet` | Full VPC subnet lifecycle through a custom resource. |
| VNI | `VirtualNetworkInterface` | VNI lifecycle. Behaviour depends on the cluster mode. |
| VLANAttachment | `VLANAttachment` | VLAN attachment lifecycle. Behaviour depends on the cluster mode. |
| FloatingIP | `FloatingIP` | Floating IP lifecycle through the VPC API. |
| VPCNetworkGateway | `VPCNetworkGateway` | The combined gateway and router: optional VPC uplink, floating IP and VPC routes, plus the router pod with NAT, DHCP and firewall. |
| VPCVirtualMachine | `VPCVirtualMachine` | Creates owned VNIs and generates a KubeVirt VM with the MAC address and IP injected. |

The manager also runs reconcilers for tenants, firewall policies, load balancers, site VPNs and sites. This page does not cover them. See `cmd/manager/main.go`.

### BFF service

The BFF is a Go HTTP service that gathers VPC API, Kubernetes API and Thanos data for the console plugin. It runs as its own Deployment on port 8443 with TLS.

- It authenticates every request with a bearer token, checked through a Kubernetes TokenReview. It never trusts identity headers.
- It authorizes each request through a Kubernetes SubjectAccessReview against the cluster-wide `vpcnetworking` resource. Reads (GET and HEAD) need `get` and every other method needs `update`.
- It exposes REST endpoints for security groups, network ACLs, VPCs, zones, topology, cluster information and more.

### Console plugin

An OpenShift Console dynamic plugin built with TypeScript, React and PatternFly. It uses Webpack Module Federation to join the existing console. An nginx pod serves it on port 9443. Data flows from the console, through the console proxy to the plugin, through the plugin proxy to the BFF, and from there to the VPC API, the Kubernetes API and Thanos.

## Custom resources

The operator defines its custom resources in the `vpc.rovs.ibm.com/v1alpha1` API group. The ones that manage VPC resources and VMs are:

| Resource | Short name | Scope | Represents |
|---|---|---|---|
| `VPCSubnet` | `vsn` | Namespaced | A VPC subnet managed by the operator |
| `VirtualNetworkInterface` | `vni` | Namespaced | A VPC virtual network interface |
| `VLANAttachment` | `vla` | Namespaced | A VLAN attachment on a bare metal server |
| `FloatingIP` | `fip` | Namespaced | A VPC floating IP |
| `VPCNetworkGateway` | `vng` | Namespaced | A combined gateway and router. An optional uplink adds a VNI, a floating IP and VPC routes. A router pod adds NAT, DHCP and firewall. With no uplink it is an internal router between segments |
| `VPCVirtualMachine` | `vvm` | Namespaced | A VM together with its VNIs |

The group also holds `Tenant`, `WorkloadGroup`, `FirewallPolicy`, `VPCSite`, `VPCSiteVPN` and `VPCLoadBalancer`, which this page does not cover.

Each resource follows the same pattern:

- **Spec** holds the desired state.
- **Status** holds the observed state: VPC resource IDs, sync status and last sync time.
- **Finalizer** makes sure cleanup happens before deletion.
- **SyncStatus** is `Synced`, `Pending` or `Failed`.

### One resource for gateway and router

The earlier operator split the work between a `VPCGateway` (VPC API resources, no pod) and a `VPCRouter` (the pod). This operator merges them into `VPCNetworkGateway`:

- One resource manages the uplink VNI, floating IP, VPC routes, router pod, NAT, DHCP and firewall.
- One reconciler handles the VPC API calls and the pod in a single loop.
- One status tracks both the VPC resource state and pod readiness.
- The merge gives up one gateway serving many routers, and the host-VRF mode.

`spec.uplink` is a pointer. When it is set, the resource is a full gateway. When it is nil, the resource is an internal router with no VPC uplink:

| Mode | `spec.uplink` | Floating IP | VPC routes | Router pod |
|---|---|---|---|---|
| Full gateway | set | optional | yes | yes: NAT, DHCP, firewall |
| Internal router | nil | no | no | yes: IP forwarding, DHCP, firewall |

The router pod attaches to the named LocalNet networks through Multus and enables IP forwarding between them.

## Repository layout

| Path | Content |
|---|---|
| `api/v1alpha1/` | Custom resource type definitions |
| `cmd/manager/` | Operator entry point |
| `cmd/bff/` | BFF service: handlers, auth, credentials, Thanos client, models |
| `pkg/controller/` | Reconcilers, one folder each (`cudn`, `udn`, `node`, `vpcsubnet`, `vni`, `vlanattachment`, `floatingip`, `networkgateway`, `vpcvm` and more) |
| `pkg/vpc/` | VPC API client |
| `pkg/rovs/` | ROVS containers API client |
| `pkg/annotations/` | Annotation key constants |
| `pkg/finalizers/` | Finalizer helpers |
| `router/` | The router image |
| `console-plugin/` | OpenShift Console plugin |
| `deploy/helm/rovs-vpc-cni-lite/` | Helm chart for the operator, BFF and plugin |

## Design decisions

| Decision | Reason |
|---|---|
| Operator, not CNI plugin | VPC API calls are slow and asynchronous, 1 to 3 seconds. A CNI call is synchronous and would block pod start. The operator reconciles with retry and backoff. |
| Annotations on the CUDN | The upstream OVN-Kubernetes CUDN resource stays untouched, and there are no extra objects to manage. |
| Separate resources for VPC objects | `VPCSubnet`, `VirtualNetworkInterface`, `VLANAttachment` and `FloatingIP` give standard status, conditions and `kubectl` visibility. |
| `VPCVirtualMachine` for VPC-networked VMs | The VM gets its VPC identity when it is generated. The earlier mutating webhook is gone. It rejected VMs on non-CUDN Multus networks, and with `failurePolicy: Fail` it made every VM creation depend on the operator. |
| One CUDN, one VPC subnet | One CUDN is one VPC subnet in one zone. A multi-zone setup uses several CUDNs. |
| Administrator-managed security groups and ACLs | You create them and name them in the CUDN annotations. The operator attaches them and does not manage their rules. |
| Two cluster modes | ROVS and RYO differ only in how a VNI reaches a worker. |
| Idempotent VPC operations | Every create uses resource tags (cluster ID, namespace and name) to find an existing resource, so a retry makes no duplicate. |
| No orphan garbage collector | Finalizers do the cleanup. |

## Authentication and authorization

### Operator to VPC API

The operator authenticates with an IBM Cloud API key (`VPC_API_KEY`) that comes from a Kubernetes Secret. The VPC Go SDK's IAM authenticator exchanges the key for a bearer token.

### Console plugin to BFF

The plugin passes the user's bearer token. The BFF checks it with a TokenReview and then asks for a SubjectAccessReview, as described under "BFF service".

## Where these come from

- `cmd/manager/main.go` in the source files of this series: the registered reconcilers and the absence of webhooks.
- `cmd/bff/internal/auth/gate.go`: the BFF authentication and authorization.
- `deploy/helm/rovs-vpc-cni-lite/crds/`: custom resource names, short names and scope.

## Next steps

- [Trace VM traffic through the VPC CNI data path](data-path.md): the packet flow between a VM and the VPC.
- [Understand how the VPC CNI operator reconcilers work](operator-internals.md): the reconcilers in detail.
- [Choose ROVS or RYO mode for the VPC CNI operator](dual-cluster-mode.md): how the two modes differ.
