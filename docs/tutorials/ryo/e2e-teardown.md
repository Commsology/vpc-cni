# Delete a VM and its VPC resources with ROVS VPC CNI

Delete a VPCVirtualMachine, its LocalNet network and its namespace in order, so the operator releases every VPC resource and nothing is left to bill.

This tutorial is for clusters you own, in `clusterMode: unmanaged` (RYO). It uses only the custom resources: deletion cascades through owner references and the operator's finalizers, so you never call the VPC API to delete anything. It is the companion of [Give a VM a floating IP on a LocalNet with ROVS VPC CNI](e2e-localnet-vvm-ping.md). On a managed ROVS cluster, use [Delete ROVS VPC CNI resources in the right order](../rovs/08-teardown.md).

By the end of this tutorial you will have:

- a deleted `VPCVirtualMachine`, with its KubeVirt VM and its virtual network interface (VNI) released in the VPC;
- a deleted `ClusterUserDefinedNetwork`, with its VPC subnet, VLAN attachment and NNCP gone;
- a deleted namespace;
- a check that no custom resource, subnet or VNI with the test name remains.

![Diagram: Deleting the stack removes three things in order. First the VPCVirtualMachine e2e-t1-vm in the cluster, whose finalizer releases its virtual network interface in the VPC. Second the network e2e-t1-localnet, which removes the subnet and the VLAN attachment on the bare metal node. Third the namespace e2e-t1.](../../images/e2e-teardown.drawio.svg)

[Download the diagram](../../images/e2e-teardown.drawio.svg) to open and edit it in draw.io. Grey labels mark where things live. Bold labels are deleted here, in the numbered order.

1. The VM and its virtual network interface (step 1).
2. The network, which removes its subnet and VLAN attachment (step 2).
3. The namespace (step 3).

## Before you begin

- A stack from the LocalNet tutorial exists. This page uses the names `e2e-t1-vm` (the `VPCVirtualMachine`), `e2e-t1-localnet` (the CUDN) and `e2e-t1` (the namespace). Replace them with your own.
- `<vpc-id>` is the ID of the VPC, and the `ibmcloud` CLI targets the region of the VPC.

## Terms used in this tutorial

- **Owner reference:** a link from a child resource to its owner. Deleting the owner deletes the child.
- **Finalizer:** a marker on a resource that holds it in `Terminating` until a controller has cleaned up what the resource owns.
- **`VPCVirtualMachine`:** the operator's resource that creates the KubeVirt VM and a `VirtualNetworkInterface`.
- **`VirtualNetworkInterface` (VNI):** the operator's resource for a VPC virtual network interface. Its finalizer deletes the VPC interface and releases its reserved IP.
- **CUDN:** `ClusterUserDefinedNetwork`, the OVN-Kubernetes resource that defines a network.
- **NAD:** network attachment definition. The CUDN generates one, and a running VM pod holds it.
- **`user-defined-network-protection`:** the OVN finalizer that keeps a CUDN in `Terminating` while a pod still uses its NAD.
- **VLAN attachment:** the VPC resource that attaches a VLAN to a bare metal server. In RYO mode the operator owns its whole lifecycle.
- **NNCP:** `NodeNetworkConfigurationPolicy`. The operator creates one for the LocalNet bridge.
- **Reserved IP:** an address in a subnet that the VPC keeps for one interface.

## Why the order matters

Delete the `VPCVirtualMachine` first. While the VM pod runs, it holds the NAD. That blocks the OVN `user-defined-network-protection` finalizer and leaves the CUDN in `Terminating`.

## Step 1: Delete the VPCVirtualMachine

Deleting the VM deletes the KubeVirt VM and the `VirtualNetworkInterface` through owner references. The `VirtualNetworkInterface` reconciler runs its finalizer, which deletes the VPC interface and releases its reserved subnet IP, before the resource is removed.

```bash
kubectl delete vpcvirtualmachine e2e-t1-vm -n e2e-t1
kubectl get vm,vmi -n e2e-t1
kubectl get virtualnetworkinterface -n e2e-t1
```

Both `get` commands list nothing. Confirm the VPC side.

```bash
ibmcloud is virtual-network-interfaces | grep e2e-t1-vm || echo "VPC VNI released"
```

The command prints `VPC VNI released`.

## Step 2: Delete the CUDN

Deleting the CUDN starts the reconciler's finalizers.

```bash
kubectl delete clusteruserdefinednetwork e2e-t1-localnet
```

The finalizers do three things:

- They delete the VPC subnet. In RYO mode the reconciler owns the whole subnet lifecycle. It deletes the subnet only when the subnet has no active reserved IPs. If the network's own VM interfaces are still releasing, the reconciler requeues and keeps the finalizer, so the subnet is not orphaned. After 8 attempts it keeps the subnet, logs a `SubnetInUse` event and releases the finalizer, so that a holder outside the cluster cannot leave the CUDN in `Terminating`. Deleting the VM first lets the subnet delete cleanly on the next reconcile.
- They delete the VLAN attachment, which detaches it from the bare metal node.
- They remove the generated NAD once no pod uses it. The VM from step 1 must be gone first.

A public gateway on the subnet does not block the subnet delete, and the shared public gateway is left in place. Check the results.

```bash
kubectl get vlanattachment -A | grep e2e-t1-localnet || echo "VLANAttachment gone"
kubectl get nncp localnet-e2e-t1-localnet || echo "NNCP gone"
ibmcloud is subnets --vpc <vpc-id> | grep e2e-t1-localnet || echo "VPC subnet gone"
```

Each command prints its "gone" message, or for the NNCP a not-found error from `kubectl`.

## Step 3: Delete the namespace

```bash
kubectl delete namespace e2e-t1
```

## Step 4: Check that nothing is left

Look for custom resources and VPC resources with the test name.

```bash
kubectl get clusteruserdefinednetwork,vpcvirtualmachine,virtualnetworkinterface,vlanattachment,vpcsubnet -A | grep e2e-t1 || echo "no e2e-t1 CRs remain"
ibmcloud is subnets --vpc <vpc-id> | grep e2e-t1 || echo "no e2e-t1 subnet"
ibmcloud is virtual-network-interfaces | grep e2e-t1 || echo "no e2e-t1 VNIs"
```

Each command prints its "no e2e-t1" message when nothing is left.

## If a step fails

| Symptom | Cause | Fix |
|---|---|---|
| The CUDN stays in `Terminating` | A running VM pod still holds the NAD | Delete the `VPCVirtualMachine` and its VMI completely first |
| The CUDN stays in `Terminating` and the subnet is not yet deleted | Teardown is requeueing while the subnet still has active reserved IPs, because the VM's VNI is still releasing | This is expected. Delete the VM first. It clears within a few reconciles. After 8 attempts the operator keeps the subnet and logs a `SubnetInUse` event, and you delete the subnet by hand |
| A `VLANAttachment` stays | The operator is not running, or the VPC API returned an error | Check the operator logs. The VPC detach may be retrying with backoff |
| `ibmcloud is subnet` or `vni` shows `not_found` or an empty list after the delete, and you are not sure it is gone | The CLI may target the wrong region. Get and list calls are region-scoped, and another session can change the shared target | Run `ibmcloud target -r <region>` and check again |
| A VPC VNI is left after the VM delete | The VNI resource was force-deleted without its finalizer running | Delete the VPC VNI directly: `ibmcloud is virtual-network-interface-delete <id> -f` |

Table 1. Symptoms, causes and fixes for the delete.

## Where these come from

- `pkg/controller/network/helpers.go`: the subnet delete retries and the `SubnetInUse` event.
- `pkg/controller/vpcvm/reconciler.go` and `pkg/controller/vni/`: the VNI finalizer and the delete order.

## Next steps

The stack is removed. For the gateway variant, [Publish a VM on a public address with ROVS VPC CNI](e2e-t3-l2-gateway-par.md) ends with the delete of a gateway and the resources it created.
