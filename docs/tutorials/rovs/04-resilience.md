# Test ROVS gateway pod and VM moves with VPC attachments


Move a gateway router pod to another worker and live-migrate a VM, and check that the VPC attachment of each follows, so that traffic keeps flowing.

Time: 30 minutes. By the end of this tutorial you will have:

- a gateway router pod moved to a chosen worker, with the uplink attachment moved to that worker and no stale attachment left behind;
- egress from the gateway that still leaves through the gateway's floating IP after the move;
- a running VM live-migrated to another worker, with its attachment on the new worker;
- a measured loss window for a ping that runs across the migration.

This tutorial does not cover the loss of a worker. The section "What happens when the worker with the active gateway member is lost" summarises that case and links the full page.

![Diagram: The router pod moves from the current worker to the target worker and its uplink attachment follows. The VM live-migrates to the target worker and its floating attachment follows.](../../images/04-resilience.drawio.svg)

The diagram shows both moves. Callout 1 is the router pod moved by `spec.pod.nodeSelector` (steps 2 and 3). Callout 2 is the uplink attachment that follows the pod (step 3). Callout 3 is the VM after live migration (steps 6 and 7). Callout 4 is the VM attachment that follows the VM (step 8). Grey labels show where the pod and VM were before the move; bold labels are what you move and check. [Download the editable diagram](../../images/04-resilience.drawio.svg).

## Why test the moves

On ROVS, the VPC attachment that carries a VLAN is bound to one specific worker. When the thing it is bound to moves to another worker, the attachment must move with it. If it does not, the failure is silent: the gateway still reports `Ready`, but its traffic lands on a worker that no longer runs the router.

The two attachments behave differently:

- The gateway's uplink attachment is pinned (`Floating=no`). When the router pod moves, the operator detaches the attachment and attaches it again on the new worker.
- A VM's attachment is floating (`Floating=yes`). ROVS moves it to follow the VM, and the operator does not take part.

## Before you begin

- [Prepare a ROVS cluster for the VPC CNI operator](00-prerequisites.md) is done, including IAM grant (c).
- The stack from [Give a ROVS LocalNet VM internet egress with VPC CNI](01-localnet-vm-egress.md) exists for steps 5 to 9, and the stack from [Route a ROVS Layer2 VM to the internet through a gateway](02-l2-gateway-egress.md) exists for steps 1 to 4. Build both, or run steps 1 to 4 and then steps 5 to 9.
- More than one worker is schedulable. Check the count:

  ```bash
  oc --context "$CTX" get nodes -l node-role.kubernetes.io/worker -o name | wc -l
  ```

The commands use these placeholders. Replace each one once.

- `$CTX` is your `oc` context for the cluster.
- `<CLUSTER_ID>` is the ID of the cluster.
- `<VLAN>` is the VLAN ID of the gateway's uplink network (311 in tutorial 02) in steps 1 to 4, and of the VM's network (310 in tutorial 01) in steps 5 to 9.
- `<KEY>` is the SSH private key for the VM user.

## Terms used in this tutorial

- **VNI:** virtual network interface, the VPC object that holds a MAC address and a reserved IP address.
- **Attachment:** the binding of a VNI to a VLAN on one worker, made through the ROVS containers API. `ibmcloud ks vni ls` lists attachments.
- **Pinned attachment (`Floating=no`):** an attachment tied to one worker. The gateway's uplink uses it.
- **Floating attachment (`Floating=yes`):** an attachment that ROVS moves to follow its VM to a new host.
- **`VPCNetworkGateway` (`vng`):** the custom resource that builds a gateway: an uplink VNI, a floating IP, VPC routes and a router pod.
- **`uplinkWorkerID`:** the status field that records the worker where the gateway's uplink is attached.
- **`spec.pod.nodeSelector`:** the gateway field that limits the workers its router pod can run on.
- **Live migration:** moving a running VM to another worker without stopping it. `vmim` is the short name of the migration object.
- **`virtctl`:** the KubeVirt command-line tool for VMs.

## Step 1: Record where the gateway is now

Three values must agree before you move anything: the worker the gateway records, the node the pod runs on, and the worker in the attachment list.

```bash
oc --context "$CTX" -n nrt-phase3 get vng nrt-phase3-gw \
  -o jsonpath='attached={.status.uplinkAttached} worker={.status.uplinkWorkerID}{"\n"}'
oc --context "$CTX" -n nrt-phase3 get pod vng-nrt-phase3-gw -o jsonpath='{.spec.nodeName}{"\n"}'
ibmcloud ks vni ls --cluster-id <CLUSTER_ID> | grep <VLAN>
```

The `uplinkWorkerID`, the pod's node and the worker column of `ks vni ls` name the same worker. If they differ, the data path is already broken, and the move test is not meaningful until you fix that.

## Step 2: Move the router pod to a different worker

Pin the router pod to another worker with `spec.pod.nodeSelector`. This makes the move certain, instead of waiting for the scheduler to pick a new node. Set `TARGET` to the name of a worker other than the current one.

```bash
TARGET=<a different worker node name>
oc --context "$CTX" -n nrt-phase3 patch vng nrt-phase3-gw --type=merge \
  -p "{\"spec\":{\"pod\":{\"nodeSelector\":{\"kubernetes.io/hostname\":\"$TARGET\"}}}}"
```

The command prints that the gateway was patched. The operator now recreates the pod on `$TARGET`.

## Step 3: Watch the uplink attachment move

The operator detaches the attachment from the old worker and attaches it on the new one. Watch the gateway status, and list the attachments for the VLAN.

```bash
oc --context "$CTX" -n nrt-phase3 get vng nrt-phase3-gw \
  -o jsonpath='worker={.status.uplinkWorkerID}{"\n"}' -w
ibmcloud ks vni ls --cluster-id <CLUSTER_ID> | grep <VLAN>
```

`uplinkWorkerID` changes to `$TARGET`, and exactly one attachment exists for the VLAN, on `$TARGET`. The pod and the attachment reached the target worker in 23 seconds. A second, stale attachment on the old worker means the detach did not run.
<!-- ev: t8a-move -->

If you delete the router pod instead, the operator recreates it at once, and the pod was Running in 6 seconds.

## Step 4: Check that egress survived the move

Run a request from the router pod to a public address that echoes the caller's IP address.

```bash
oc --context "$CTX" -n nrt-phase3 exec vng-nrt-phase3-gw -- \
  curl -sS --max-time 15 https://1.1.1.1/cdn-cgi/trace | grep '^ip='
```

The `ip=` line shows the gateway's floating IP, the same address as before the move.
<!-- ev: t8a-egress -->

To restore the gateway, remove the node selector. The operator moves the attachment again, in the other direction.

```bash
oc --context "$CTX" -n nrt-phase3 patch vng nrt-phase3-gw --type=json \
  -p '[{"op":"remove","path":"/spec/pod/nodeSelector"}]'
```

## Step 5: Record where the VM is now

The VM from tutorial 01 has a floating attachment. Record the node it runs on and the worker in the attachment list.

```bash
oc --context "$CTX" -n nrt-phase2 get vmi nrt-phase2-vm -o jsonpath='{.status.nodeName}{"\n"}'
ibmcloud ks vni ls --cluster-id <CLUSTER_ID> | grep <VLAN>
```

The two outputs name the same worker.

## Step 6: Start a continuous ping

A ping that runs across the migration measures how long the VM loses connectivity. Run it in the first shell with `virtctl ssh`, using the scratch kubeconfig described in [Prepare a ROVS cluster for the VPC CNI operator](00-prerequisites.md). It sends 200 pings at 0.5-second intervals and prints the last 20 lines.

```bash
virtctl -n nrt-phase2 ssh vm/nrt-phase2-vm --username fedora --identity-file <KEY> \
  -c "ping -i 0.5 -c 200 1.1.1.1" | tail -20
```

The ping runs for about 100 seconds. Leave it running and open a second shell for step 7.

## Step 7: Migrate the VM

In the second shell, start the live migration and watch the migration object.

```bash
virtctl -n nrt-phase2 migrate nrt-phase2-vm
oc --context "$CTX" -n nrt-phase2 get vmim -w
```

The migration object runs until its phase is `Succeeded`. When the ping in the first shell ends, its summary shows the loss. In one test, a 200-packet ping across the migration received 198 packets: 1% loss, exactly 2 packets in a row, a switchover of about 1 second.
<!-- ev: t8b-migrate -->

## Step 8: Check that the attachment followed the VM

Read the VM's node and the attachment list again.

```bash
oc --context "$CTX" -n nrt-phase2 get vmi nrt-phase2-vm -o jsonpath='{.status.nodeName}{"\n"}'
ibmcloud ks vni ls --cluster-id <CLUSTER_ID> | grep <VLAN>
```

The VM is on a new node, and the worker column of the attachment follows it. The attachment stayed `Floating=yes` throughout. The operator does not move VM attachments. ROVS does, so an attachment that does not follow is a ROVS or VPC problem to report to IBM, not an operator problem.
<!-- ev: t8b-follow -->

## Step 9: Migrate the VM back

Run the migration again to return the VM to its first worker.

```bash
virtctl -n nrt-phase2 migrate nrt-phase2-vm
```

The command starts a second migration. Repeat step 8 to confirm the attachment follows again.

## What happens when the worker with the active gateway member is lost

Steps 1 to 4 move one router pod. A gateway with high availability on has two router pods, one active and one standby, and survives the loss of the worker that holds the active one. [Understand failover for VPC CNI network gateways](../../operations/gateway-failover.md) has the full account. This is a summary.

The figures come from a hard reset of that worker in a separate test cluster. They are not steps of this tutorial. They include the 8 seconds or so that the node takes to die.

| Gap | Measured | Goal |
|---|---|---|
| Segment | 5.0 to 5.8 s | 8 s |
| Outbound | 5.4 to 7.1 s | 20 s |
| Inbound | 6.5 to 7.5 s | 20 s |

Table 1. Traffic gaps after a hard reset of the worker with the active member.

- Each run had one promotion.
- Any operator replica can act on the failure. It does not wait for a new operator leader. This needs two operator replicas on different workers, which is the chart default.
- The old active becomes the standby. If its worker is lost, the operator deletes that pod at once and the scheduler places a new one on a healthy worker. The pod was removed 56 seconds after the reset.
- The replacement standby needs a healthy worker with room and a router image it can pull. If no worker has room, or the only image-registry pod ran on the lost worker, the standby waits until that worker returns. The image pull took about 275 seconds. Until a standby is back, the gateway has no failover target and raises a `StandbyLost` event. A second loss in that time is an outage.
<!-- ev: worker-loss -->

## If it fails

| Symptom | Meaning |
|---|---|
| `uplinkWorkerID` stays the same after the pod moved | The operator is not detecting that the pod moved. Use an operator version that watches the router pod and compares `spec.pod.nodeSelector`. |
| Two attachments for the VLAN in `ks vni ls` | The detach failed. The stale attachment blocks reuse of the VLAN. |
| The gateway is `Ready` but has no egress | The uplink is attached to the wrong worker. This is the silent failure that this tutorial exists to catch. |

## Next steps

Leave the stacks in place if you continue with the next tutorials. To remove everything, follow [Delete ROVS VPC CNI resources in the right order](08-teardown.md).

- [Route inbound traffic to a ROVS VM with a PAR](05-gateway-ingress-par.md) adds inbound traffic to the gateway from tutorial 02.

## Where these come from

- Gateway failover: [Understand failover for VPC CNI network gateways](../../operations/gateway-failover.md)
- ROVS containers API attachment behaviour: the operator's data-path reference, [Trace VM traffic through the VPC CNI data path](../../reference/data-path.md)
