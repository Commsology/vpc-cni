# Delete ROVS VPC CNI resources in the right order

Delete the VMs, gateway, networks and namespace of a ROVS VPC CNI setup in order, then check that no VPC subnet, VNI or floating IP is left to bill.

By the end of this tutorial you will have:

- deleted the temporary SSH rule, the VMs, the gateway, the networks and the namespace, in that order;
- confirmed on the cluster that none of the objects remain;
- confirmed in the VPC that no subnet, virtual network interface, VLAN attachment or floating IP remains;
- the commands that find out why a network stays in `Terminating`.

This page ends every scenario in this folder. Run it after [Route a ROVS Layer2 VM to the internet through a gateway](02-l2-gateway-egress.md), [Give a ROVS LocalNet VM internet egress with VPC CNI](01-localnet-vm-egress.md), or any of the later scenarios.

![Diagram: Five objects are deleted in order: first the temporary SSH rule in the VPC security group, then the VMs, the gateway, the networks and the namespace in the cluster. Dashed arrows lead from the VMs, the gateway and the networks to the VPC resources that each deletion releases: the VNIs of the VMs, the uplink VNI with its floating IP, and the VPC subnet of each network.](../../images/08-teardown.drawio.svg)

[Download the diagram](../../images/08-teardown.drawio.svg) to open and edit it in draw.io. Bold labels are deleted in this tutorial, in the order of the numbers. Grey labels are the VPC resources that each deletion releases.

1. The temporary SSH rule in the VPC security group, if you added one.
2. The VMs. Each VM's VNIs are deleted with it.
3. The gateway. Its uplink VNI and floating IP are deleted with it.
4. The networks. Each network's VPC subnet is deleted with it.
5. The namespace.

## Before you begin

- You ran one of the scenarios in this folder and have its resources.
- `oc` is signed in to the cluster. [Prepare a ROVS cluster for the VPC CNI operator](00-prerequisites.md) covers the sign-in and the access that the operator needs.
- `ibmcloud` is signed in to the account that holds the VPC.

The steps use these placeholders. Replace each one once and keep the value.

- `<cluster>/<cluster-id>/admin` is the name of your `oc` context.
- `<ns>` is the namespace that holds the VMs and the gateway.
- `<name>` is the name of one VM or of the gateway. Repeat the command for each one.
- `<localnet>` and `<l2>` are the names of the networks that the scenario made. List every network that the scenario made.
- `<prefix>` is the name prefix that the scenario gave its resources.
- `<region>` and `<resource-group>` are the region and resource group of the VPC.
- `<VPC_ID>` and `<CLUSTER_ID>` are the IDs of the VPC and of the cluster.
- `<SG_ID>` and `<RULE_ID>` are the IDs of the security group and of the temporary rule.
- `<VLAN>` is the VLAN ID of the LocalNet network.
- `<address>` is the floating IP address of the gateway.

## Terms used in this tutorial

- **Finalizer:** a marker on a Kubernetes object. Kubernetes does not remove the object until the controller that owns the marker finishes its clean-up and removes the marker. Each layer of this operator uses a finalizer to release its VPC resources.
- **`vvm`:** the short name of the `VPCVirtualMachine` resource. Its finalizer detaches and deletes the VM's child VNIs.
- **`vng`:** the short name of the `VPCNetworkGateway` resource. It is the gateway and router for a set of networks.
- **CUDN:** a `ClusterUserDefinedNetwork`, a cluster-wide network that OVN-Kubernetes builds. Here it is a LocalNet or Layer 2 network. Its finalizer deletes the VPC subnet.
- **VNI:** a virtual network interface in the VPC. A VM's interface and the gateway's uplink are VNIs.
- **VLAN attachment:** the link that binds a VLAN to a network interface of a cluster worker. On ROVS the containers API holds it, and `ibmcloud ks vni ls` lists it.
- **Floating IP:** a public IPv4 address in the VPC that is bound to a VNI. It bills while it exists.
- **Detach before delete:** the gateway first detaches its uplink VNI from the cluster through the containers API, and only then deletes the VNI. A VNI that is still attached cannot be deleted.

## Why the order matters

Each layer's finalizer releases VPC state. A layer that is deleted before the layers that depend on it have finished leaves VPC resources that nothing owns, and some of them bill. Delete from the inside out and let each step finish before the next.

## Step 1: Remove the temporary SSH rule

If you added the temporary SSH access from [Route a ROVS Layer2 VM to the internet through a gateway](02-l2-gateway-egress.md), step 4, remove its security group rule first. The rule outlives every other object, because it is a VPC resource and no object in the cluster owns it. Skip this step if you added no rule.

```bash
ibmcloud is security-group-rules <SG_ID>
ibmcloud is security-group-rule-delete <SG_ID> <RULE_ID> -f
```

The first command lists the rules of the group, with their IDs. The second command deletes the temporary rule.

## Step 2: Delete the VMs

Delete each `VPCVirtualMachine`. Its finalizer detaches the VM's child VNIs and deletes them. `--wait=true` makes the command return when the object is gone.

```bash
export CTX=<cluster>/<cluster-id>/admin
oc --context "$CTX" -n <ns> delete vvm <name> --wait=true
```

The command returns when the VM and its VNIs are gone.

## Step 3: Delete the gateway

Delete the `VPCNetworkGateway`. The operator detaches the uplink VNI through the containers API, deletes the VNI and releases the floating IP.

```bash
oc --context "$CTX" -n <ns> delete vng <name> --wait=true
```

The command returns when the gateway is gone.

## Step 4: Delete the networks

Delete every CUDN that the scenario made. The CUDN finalizer deletes the VPC subnet of each one.

```bash
oc --context "$CTX" delete clusteruserdefinednetwork <localnet> <l2> --wait=true
```

If a network stays in `Terminating`, go to "If a network stays in Terminating" at the end of this page.

## Step 5: Delete the namespace

Delete the namespace after the networks.

```bash
oc --context "$CTX" delete namespace <ns>
```

## Step 6: Check the cluster

Check that the objects are gone.

```bash
oc --context "$CTX" get ns <ns>
oc --context "$CTX" get clusteruserdefinednetwork | grep <prefix>
oc --context "$CTX" get vni,vla,vpcsubnet,vvm,vng -A | grep <prefix>
```

The first command reports `NotFound`. The second and third print nothing.

## Step 7: Check the VPC

Kubernetes objects that are gone do not prove that the VPC resources went with them. Check each kind in the VPC.

```bash
ibmcloud target -r <region> -g <resource-group>
ibmcloud is subnets --vpc <VPC_ID> | grep <prefix>
ibmcloud is virtual-network-interfaces | grep <prefix>
ibmcloud ks vni ls --cluster-id <CLUSTER_ID> | grep " <VLAN> "
ibmcloud is floating-ips | grep <address>
```

Each command prints nothing for a clean teardown. The commands check, in order, the subnets, the VNIs, the cluster's VLAN attachments and the floating IP. A VLAN attachment that remains means the detach did not run. A floating IP that remains bills, so check it explicitly.

In a run of these commands, the subnet list was `[]`, the VNI search returned 0 matches, no VLAN attachment was listed and the floating IP list was `[]`.
<!-- ev: vpc-check -->

A VLAN ID and a CIDR that stay claimed block the next person on a shared cluster. After a clean teardown the VLAN shows no attachment and the CIDR shows no subnet, so both are free to reuse.

## Step 8: Read the operator log

The gateway's detach-before-delete and the VM's VNI clean-up are logged. Find the pod of the operator, then search its log for `detach`.

```bash
POD=$(oc --context "$CTX" -n rovs-vpc-cni-lite get pods --no-headers | \
  awk '$1 ~ /^rovs-vpc-cni-lite-[a-z0-9]+-[a-z0-9]+$/ && $3=="Running" {print $1}')
oc --context "$CTX" -n rovs-vpc-cni-lite logs $POD --since=10m | grep -i detach
```

The output contains the detach lines of the gateway teardown.

## Errors you can ignore

Two error-level lines of this form appear during teardown:

```
Operation cannot be fulfilled on <resource>: the object has been modified;
please apply your changes to the latest version and try again
```

They are optimistic-concurrency conflicts: two writers changed the object at the same moment. The controller retries and the deletes complete. They are not a failure.
<!-- ev: noise -->

## If a network stays in Terminating

Read which finalizers remain on the network.

```bash
oc --context "$CTX" get clusteruserdefinednetwork <name> -o jsonpath='{.metadata.finalizers}{"\n"}'
```

The output names the finalizer that holds the network.

- **`vpc.rovs.ibm.com/cudn-cleanup`** belongs to this operator. The subnet still has active reserved IPs, so something still uses it. The reconciler requeues and gives up after a bounded number of attempts. It keeps the subnet rather than orphan it, and records a `SubnetInUse` warning event. Find and delete what uses the subnet.
- **`k8s.ovn.org/user-defined-network-protection`** belongs to OVN. It holds the network while any namespace that it targets still exists. Delete the namespace. If the namespace was already deleted, run the delete again: a namespace delete that was interrupted, for example by a killed command, leaves the namespace `Active` and the network waiting on it.

A Layer 2 network stayed in `Terminating` for more than 25 minutes after its namespace and all its pods were gone. The cluster reported:

```
cannot remove cluster UDN, controller for network cluster_udn_<name> is still running
```

This operator's finalizer had already been released, so nothing in this operator held the network. Do not remove OVN's finalizer by hand. That can orphan OVN logical-network state, and on a shared cluster it affects everyone else's networks. The network is inert: it has no VPC resources and no pods. If it never clears, the cluster owner resolves it on the OVN side.
<!-- ev: stuck-cudn -->

## Where these come from

- `pkg/controller/network/helpers.go`: the subnet delete retries and the `SubnetInUse` event.
- `pkg/controller/vni/` and `pkg/controller/vpcvm/`: the finalizers that make the order matter.
- `test/e2e/rovs/precheck.sh`: the checks that read the cluster and the VPC after a delete.

## Next steps

Nothing is left to clean up. To start again, pick a scenario from [Choose VPC CNI tutorials for your cluster mode](../README.md).
