# Understand how the VPC CNI operator reconcilers work

This page describes how the VPC CNI operator manager starts, and what each main reconciler watches, creates and deletes in the cluster and in IBM Cloud VPC.

![Diagram: The operator manager's reconcilers watch networks and nodes in the cluster and create VPC subnets, VNIs, VLAN attachments, floating IPs and routes in IBM Cloud VPC. The gateway and VM reconcilers watch gateways and VMs and create router pods in the cluster.](../images/operator-internals.drawio.svg)

[Download the diagram](../images/operator-internals.drawio.svg) to open and edit it in draw.io. Bold: reconcilers. Grey: what they watch or create.

1. Subnet and VLAN attachments for LocalNet networks
2. VPC resource lifecycle, by cluster mode
3. The gateway router pod and the VM with its VNIs

## Terms used in this page

- **Reconciler**: a control loop that compares a resource's desired state with the real state and makes them match. It runs again after an error, with exponential backoff.
- **Finalizer**: a marker on a Kubernetes object that blocks deletion until the operator has cleaned up.
- **CUDN / UDN**: ClusterUserDefinedNetwork and UserDefinedNetwork, the OVN-Kubernetes network resources. The CUDN is cluster-scoped and the UDN is namespaced.
- **LocalNet**: an OVN-Kubernetes topology that bridges a VM network to a physical VLAN.
- **VNI**: virtual network interface, the VPC resource that holds a MAC address, a reserved IP and security groups.
- **VLAN attachment**: the VPC resource that connects a VLAN on a bare metal server to a VPC subnet.
- **ROVS / RYO**: the two cluster modes. See [Choose ROVS or RYO mode for the VPC CNI operator](dual-cluster-mode.md).
- **NNCP**: NodeNetworkConfigurationPolicy, the NMState resource that sets an OVN bridge mapping on workers.
- **Router pod**: the privileged pod of a `VPCNetworkGateway`. It forwards traffic and does NAT, DHCP and firewalling.
- **Multus**: the Kubernetes component that attaches extra network interfaces to a pod.
- **Idempotent**: safe to repeat. A repeated VPC create finds the resource it made before and makes no second one.

## What changed from the earlier operator

The earlier operator had a VM reconciler, a mutating webhook, a `VPCGateway` and `VPCRouter` pair, and an orphan garbage collector. This operator has none of them:

- A `VPCVirtualMachine` reconciler replaces the webhook and the VM reconciler.
- A single `VPCNetworkGateway` replaces `VPCGateway` and `VPCRouter`.
- Finalizers replace the orphan garbage collector.

## Manager lifecycle

The operator is one Go binary (`cmd/manager/main.go`) that uses the controller-runtime `Manager`. On start it:

1. Reads its settings from environment variables. These are required: `VPC_API_KEY`, `VPC_REGION`, `CLUSTER_ID`, `VPC_ID`, `VPC_ZONE`, `VPC_RESOURCE_GROUP_ID` and `GATEWAY_IMAGE`. The manager exits if one is empty. `CLUSTER_MODE` selects the mode (`rovs` or `unmanaged`, the default).
2. Creates the VPC API client with a rate limiter of 10 concurrent calls.
3. On a ROVS cluster, creates the containers API client.
4. Creates the controller manager with leader election. The lease name is `rovs-vpc-cni-lite.vpc.rovs.ibm.com`. Lease duration, renew deadline and retry period are command-line flags.
5. Registers the reconcilers.
6. Starts the manager and blocks until it gets a signal.

No admission webhook is registered, so the manager never starts a webhook server.

## CUDN reconciler

**Package:** `pkg/controller/cudn/`. **Watches:** `ClusterUserDefinedNetwork`.

The reconciler handles two topologies:

- **LocalNet:** creates VPC resources, as described next.
- **Layer2:** needs no VPC resources. The reconciler adds no finalizer, and removes the `cudn-cleanup` finalizer if an earlier version added one.

### LocalNet creation

1. Skip the CUDN if it carries no `vpc.rovs.ibm.com/` annotation. It is not opted in.
2. Check the required annotations: `cidr`, `vlan-id`, `security-group-ids` and `acl-id`. With `existing-subnet-id` set, only `vlan-id` is required. If one is missing, record a `MissingAnnotation` warning event and wait for the annotation to change.
3. Check tenant limits. A network that breaks them gets a `TenantRefused` event, and nothing is created in the VPC.
4. Add the `vpc.rovs.ibm.com/cudn-cleanup` finalizer.
5. Create the VPC subnet, or adopt the one named by `existing-subnet-id`. A failure requeues after 30 seconds.
6. On RYO clusters, create a VLAN attachment on every bare metal node. ROVS clusters skip this step.
7. Create the NNCP for the OVN bridge mapping, when NNCP support is enabled (`NNCP_ENABLED=true`). A failure requeues after 30 seconds.
8. Write the status annotations: `subnet-id`, `subnet-name`, `subnet-status` and `vlan-attachments`.

### LocalNet deletion

1. On RYO clusters, delete the VLAN attachments the operator created. It leaves any other attachment and records a `VLANAttachmentLeft` event.
2. Delete the VPC subnet, unless the operator adopted it or did not create it. A subnet with active reserved IPs waits and requeues. It gives up after a fixed number of attempts, so an outside holder cannot keep the CUDN in `Terminating`. A subnet the operator did not create is left, with a `SubnetLeft` event.
3. Delete the NNCP.
4. Remove the `cudn-cleanup` finalizer.

## UDN reconciler

**Package:** `pkg/controller/udn/`. **Watches:** `UserDefinedNetwork`.

The UDN reconciler is the namespaced counterpart of the CUDN reconciler. It uses the same helpers in `pkg/controller/network/` and follows the same creation and deletion flow. The finalizer is `vpc.rovs.ibm.com/udn-cleanup`.

## Node reconciler

**Package:** `pkg/controller/node/`. **Watches:** `Node`. **Filter:** only nodes whose `node.kubernetes.io/instance-type` label contains `metal`.

On ROVS clusters the reconciler does nothing. There are no VPC VLAN attachments for it to manage.

### Node join

When a bare metal node is Ready:

1. List every LocalNet CUDN and UDN.
2. For each, read the VPC subnet ID and VLAN ID from its annotations.
3. Look for an attachment that already carries the node's deterministic name. If one exists, adopt it. Otherwise create a VLAN attachment on the node.
4. Update the network's `vlan-attachments` annotation to include the node.

### Node removal

When a node is deleted:

1. List all CUDNs and UDNs.
2. Find the node's entry in each `vlan-attachments` annotation.
3. Delete the VLAN attachment through the VPC API.
4. Remove the node's entry from the annotation.

## VPCSubnet reconciler

**Package:** `pkg/controller/vpcsubnet/`. **Watches:** `VPCSubnet`.

- **Creation:** add the finalizer `vpc.rovs.ibm.com/subnet-protection`. If `status.subnetID` is empty, create the VPC subnet. Update status with `subnetID`, `syncStatus: Synced` and `lastSyncTime`.
- **Deletion:** delete the VPC subnet, then remove the finalizer.
- **Errors:** on a VPC API failure, set `syncStatus: Failed` with the message and requeue after 30 seconds.

## VNI reconciler

**Package:** `pkg/controller/vni/`. **Watches:** `VirtualNetworkInterface`. **Behaviour depends on `CLUSTER_MODE`.**

### RYO mode

1. Add the finalizer `vpc.rovs.ibm.com/vni-protection`.
2. Create the VNI through the VPC API. The settings come from the spec: `allowIPSpoofing`, `enableInfrastructureNat` and `autoDelete`. The VPC API rejects spoofing on while infrastructure NAT is off.
3. Update status: `vniID`, `macAddress`, `primaryIPv4`, `reservedIPID` and `syncStatus: Synced`.
4. Keep the VNI's security groups equal to the spec. The reconciler adds missing groups before it removes extra ones, so the VNI never has none.
5. On deletion, delete the VNI and remove the finalizer.

### ROVS mode

1. Create the VNI in your VPC account through the VPC API.
2. Attach it to the cluster through the containers API.
3. On deletion, detach it through the containers API, delete it through the VPC API, then remove the finalizer. If the platform reports the VNI half-attached, the reconciler keeps retrying and never treats it as detached.

## VLANAttachment reconciler

**Package:** `pkg/controller/vlanattachment/`. **Watches:** `VLANAttachment`. **Behaviour depends on `CLUSTER_MODE`.**

### RYO mode

1. Add the finalizer `vpc.rovs.ibm.com/vlan-protection`.
2. Create the VLAN attachment through the VPC API from `bmServerID`, `vlanID` and the subnet. The subnet comes from `subnetID` or `subnetRef`. While a `subnetRef` is unresolved, the reconciler sets `syncStatus: Pending` and requeues after 15 seconds.
3. Update status: `attachmentID`, `attachmentStatus: attached` and `syncStatus: Synced`.
4. On deletion, delete the attachment and remove the finalizer.

### ROVS mode

A no-op. The reconciler reports `Synced` and `attached` and calls no VPC API. On deletion it removes the finalizer, if one is left from an earlier RYO reconcile.

## FloatingIP reconciler

**Package:** `pkg/controller/floatingip/`. **Watches:** `FloatingIP`.

- **Creation:** add the finalizer `vpc.rovs.ibm.com/fip-protection`. Create the floating IP with the zone and target VNI. Update status: `fipID`, `address`, `targetVNIID` and `syncStatus: Synced`.
- **Deletion:** delete the floating IP using `status.fipID`, then remove the finalizer.

## VPCNetworkGateway reconciler

**Package:** `pkg/controller/networkgateway/`. **Watches:** `VPCNetworkGateway`. **Finalizer:** `vpc.rovs.ibm.com/networkgateway-cleanup`.

One reconciler handles the VPC resources and the router pod. When `spec.uplink` is nil, it skips every VPC step.

### Creation

1. Refuse a spec whose values would be rendered unchecked into the router script, or that names another team's resources, or that breaks the owning tenant's limits. A running gateway that now breaks a rule keeps its pod, routes, VNI and floating IP. Only its status changes.
2. Add the finalizer.
3. If high availability is on, create the member pair. See [Understand failover for VPC CNI network gateways](../operations/gateway-failover.md).
4. If `spec.uplink` is set, create or verify the uplink VNI, create the floating IP when `spec.uplink.floatingIP.enabled` is true, and create the VPC routes from `spec.uplink.vpcRoutes`.
5. Create the DHCP lease volume claim and the dnsmasq ConfigMap, because the pod mounts both.
6. Create the router pod or pods. The pod attaches to the LocalNet networks through Multus.
7. On ROVS clusters, bind the uplink VLAN through the containers API, pinned to the node that runs the router pod. This runs after the pod is scheduled because the pod needs a node to pin to.
8. Update status and set the `Ready` condition from the phase.

### The router pod

The router image is built from Fedora minimal. It contains `nftables`, `dnsmasq`, `haproxy`, `strongswan`, `conntrack-tools` and the `gw-*` helper programs. The pod connects to the VPC fabric through Multus interfaces: one for the uplink and one for each connected workload network.

| Function | Tool | Purpose |
|---|---|---|
| IP forwarding | `sysctl net.ipv4.ip_forward=1` | Forward packets between interfaces |
| NAT | `nftables` | Translate between workload IPs and the gateway's VPC IP |
| Firewall | `nftables` | Optional packet filtering |
| DHCP | `dnsmasq` | Optional DHCP server for workload networks |

### Deletion

1. Remove the VM names this gateway made in DNS Services.
2. Release the floating IP. An adopted floating IP is unbound, not deleted.
3. Delete the VPC routes the gateway created.
4. Delete the ingress routing table and public address range. An adopted range stays.
5. Delete the uplink VNI, after detaching its VLAN attachment. A failed detach blocks the VNI delete. A high availability gateway has two uplink VNIs, and the finalizer waits for both.
6. Remove the finalizer.

## VPCVirtualMachine reconciler

**Package:** `pkg/controller/vpcvm/`. **Watches:** `VPCVirtualMachine`. **Finalizer:** `vpc.rovs.ibm.com/vvm-protection`.

This reconciler is the only path for a VM with VPC networking. For each entry in `spec.networks` it:

1. Reads the subnet, VLAN and VPC from the named CUDN.
2. Creates a child `VirtualNetworkInterface`, owned by the `VPCVirtualMachine`, with infrastructure NAT on and spoofing off. The security groups are the ones in the spec, plus the firewall's group for the network when one applies.
3. Waits for the VNI to sync, then reads the MAC address and reserved IP.
4. Requests a floating IP when `floatingIP` is true.
5. Generates a KubeVirt VM from `spec.virtualMachineTemplate`, with the interfaces, MAC addresses and cloud-init network data injected.
6. Sets `status.phase` to `Pending`, `Provisioning`, `Ready` or `Failed`, and records each network's VNI name, MAC address, IP and floating IP in `status.networks`.

On deletion, the reconciler deletes the generated VM. The child VNIs go with it through owner references. The reconciler then removes the finalizer.

## Other reconcilers

The manager also registers reconcilers for `Tenant`, `FirewallPolicy`, `VPCLoadBalancer`, `VPCSiteVPN` and `VPCSite`. This page does not cover them.

## VPC API client

**Package:** `pkg/vpc/`. **Interface:** `Client`, a composition of services for subnets, VNIs, VLAN attachments, floating IPs, bare metal servers, reserved IPs, routing tables, routes, public address ranges, VPNs and load balancers. `ExtendedClient` adds read access that the manager and the BFF use.

- **Idempotency.** Every create uses resource tags (cluster ID, namespace and name) to find an existing resource first.
- **Rate limiting.** A channel-based limiter allows at most 10 concurrent VPC API calls. This protects the VPC API during bulk work, such as the node reconciler creating attachments on every node.
- **Retries.** Reconcilers use the controller-runtime work queue with exponential backoff.

## Where these come from

- The reconciler packages under `pkg/controller/` in the source files of this series, and `cmd/manager/main.go` for the lifecycle.
- `pkg/vpc/client.go` and `pkg/vpc/ratelimiter.go`: the client and the rate limit.
- `router/Dockerfile`: the contents of the router image.

## Next steps

- [Trace VM traffic through the VPC CNI data path](data-path.md): how traffic flows between a VM and the VPC.
- [Choose ROVS or RYO mode for the VPC CNI operator](dual-cluster-mode.md): how the two modes differ.
