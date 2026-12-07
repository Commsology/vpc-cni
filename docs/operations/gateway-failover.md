# Understand failover for VPC CNI network gateways

When the worker running a gateway's active router pod is lost, the standby takes over within 8 seconds. This page explains how, and what it does not cover.

It applies to a `VPCNetworkGateway` with high availability on: two router pods, one active and one standby. It is for the person who runs the cluster.

![Diagram: Worker A is lost with the active router pod. Operator replica 2 on worker B sees the probe fail, asks the standby member to check, and writes a new epoch to the VPCNetworkGateway status in the Kubernetes API. The standby on worker B becomes the active member, and the operator moves the VPC routes and attachments.](../images/gateway-failover.drawio.svg)

[Download the diagram](../images/gateway-failover.drawio.svg) to open and edit it in draw.io. Bold: what happens during a promotion. Grey: what was lost.

1. Every operator replica probes both members once a second
2. One replica writes a new epoch to the status. Others lose the write
3. The standby becomes the active member
4. The operator moves the VPC routes and attachments

## Terms used in this page

- **VPCNetworkGateway**: the custom resource that creates a gateway. It holds the VPC uplink, the router pod and its NAT, DHCP and firewall settings.
- **Member**: one router pod of a high-availability gateway. A gateway has two members, one active and one standby.
- **Active member**: the member that carries traffic.
- **Standby member**: the member that waits to take over. It is the failover target.
- **Failure detector**: the code in every operator replica that probes both members of each high-availability gateway and counts missed answers.
- **Lease**: the Kubernetes object that records which operator replica is the leader. The leader renews it. It lasts 8 seconds.
- **Epoch**: a number stored in the gateway status. It goes up by one with every promotion. A member refuses an order that carries an older epoch.
- **Promotion**: making the standby member the active member. A promotion writes a new epoch and a new active member to the gateway status.
- **Witness**: the standby member, when the operator asks it whether it can still reach the active member.
- **Compare-and-swap**: a write that succeeds only if the stored value has not changed since it was read.
- **Silent active**: an active member that gives no answer at all to a probe. This differs from a member whose pod or node is gone, and from a member that answers with a fault.
- **PodDisruptionBudget**: a Kubernetes object that limits how many pods of one workload a node drain may remove at once.

## How failover works

Every operator replica runs the failure detector. It runs once a second by default. On each beat it probes both members of each high-availability gateway and counts missed answers. The default is three misses in a row. You can change both values in `spec.highAvailability.timing`: `heartbeatInterval` (minimum 500 ms) and `failureThreshold` (minimum 2).

Only one replica may act on what it sees:

- The leader acts as usual.
- A replica that is not the leader keeps probing, so its counters stay warm. It acts only when the leader's Lease has not changed for 2.5 seconds. The Lease lasts 8 seconds. The 2.5 seconds is shorter on purpose, so a backup does not wait for the Lease to expire. A replica times this on its own clock, so clock differences between nodes do not matter. If the replica cannot read the Lease, it does not act.

This matters when the worker that holds the operator leader is the one that is lost. Without this rule, the gateway waited for a new leader to be elected, which added about 10 seconds.

In a hard reset of the worker that held the active member, traffic on the segment, outbound and inbound paths resumed after gaps of 5.0 to 7.5 seconds.

### Why only one promotion wins

A slow leader and a backup can both decide to promote. Three guards make sure the roles change once:

1. **Status compare-and-swap.** A promotion is the write of a new epoch and a new active member to the gateway status. If another replica wrote first, the write fails. The loser makes no VPC call and looks again on the next beat.
2. **Epoch checks.** Before it acts, a replica re-reads the gateway without the cache. If the epoch, the active member or the failover stage has moved, it stops. The same check runs before each VPC write.
3. **The member refuses an older epoch.** The agent in each router pod keeps the highest epoch it has seen. It answers HTTP 409 to an order with a lower one.

### The standby witness check

The replica that sees the failure may be the one with a network fault. So before it replaces an active member, it asks the standby whether it can still read the active member's status port. The standby tries for up to 0.4 seconds.

- If the standby answers yes, the promotion is vetoed for that beat.
- After 5 vetoes in a row, the replica promotes anyway. The witness never blocks a failover for long.
- If the standby cannot be asked, the replica promotes on its own view.
- The witness is used only for a silent active. It is not used when the pod or node is gone, or when the agent answers with a fault. Those cases are certain.

The operator keeps a network policy that lets the two members reach each other's read-only status port. It does not open the control port.

Two more rules apply:

- If neither member answers although both pods look alive, the operator assumes it is the one cut off. It marks the gateway `Degraded` and moves nothing.
- If a member fails its probe but still answers, a second failover within 5 minutes of the last one is held back. A member that gives no answer, or a lost pod or node, is never held back.

## When the standby's worker is lost

After a promotion, the old active member is the standby. If its worker is lost, the pod is bound to a node that is not Ready. The operator deletes that pod at once, with no grace period. In the test this happened 56 seconds after the reset. The member loop then makes a new pod, and the scheduler places it on a healthy worker.

The replacement may still not start. There are two limits:

- **No room.** If no healthy worker has room for the pod, it stays pending until the lost worker returns.
- **Image registry.** If the cluster's only image-registry pod ran on the lost worker, the new worker cannot pull the router image until that worker returns. In the test this took about 275 seconds.

While the standby is missing, the gateway has no failover target. The gateway raises a `StandbyLost` event. A second loss in that window is an outage.

This rule never touches the active member. A lost active member is handled by failover.

## Operator replicas

Failover needs two operator replicas on different workers. The Helm chart default is `replicas: 2` with anti-affinity.

- **PodDisruptionBudget.** The chart adds one (`minAvailable: 1`) only when `replicas` is 2 or more and `operatorPodDisruptionBudget` is true, which is the default. It keeps one operator running through a node drain. With one replica there is no budget, and no failover without the leader.
- **`POD_NAME`.** The Deployment sets `POD_NAME` from the pod's own name. The operator uses it to say which replica promoted, in the log and in the `Failover` event. If it is empty, the host name is used.

To see who leads, read the operator log. It names the pod that holds the lease.

## Build the images in the cluster

Do not build on the laptop. See [Release images to IBM Container Registry](../release-images.md) for the full release steps. Two rules matter for failover:

- Build the operator image from the root of the source files of this series.
- Build the router image with `--from-dir=router`. A build from the root gives the operator's distroless image. It has no shell, and the router does not start.

`hack/release-images.sh` does both correctly.

## Known gaps

- **A live follower while the leader is alive.** No live test covers it. The disaster-recovery layout put one replica on the reset worker, so only unit tests cover the guards against two promotions.
- **Defunct conntrackd entries.** Each time the peer changes, the router pod keeps one defunct conntrackd entry, because the pod's first process does not reap it. The entries add up until the pod restarts. They do no harm to traffic.
- **Slow standby replacement** when no worker has room or the registry is down. See "When the standby's worker is lost".

## Where these come from

- `pkg/controller/networkgateway/ha.go` and `lease_watch.go` in the source files of this series: the detector, the guards, the witness and its limits.
- `api/v1alpha1/vpcnetworkgateway_types.go`: the `timing` fields and their minimums.
- `deploy/helm/rovs-vpc-cni-lite/values.yaml`: the operator replica default and the PodDisruptionBudget.

## Next steps

- [Understand the VPC CNI operator and its architecture](../reference/overview.md): the operator replicas and the router pod in context.
- [Test ROVS gateway pod and VM moves with VPC attachments](../tutorials/rovs/04-resilience.md): move a router pod and check that its attachments follow.
