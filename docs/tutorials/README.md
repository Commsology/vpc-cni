# Choose VPC CNI tutorials for your cluster mode

Pick the tutorial set that matches your cluster mode. ROVS clusters use the `rovs/` set and clusters you own use the `ryo/` set. Mixing the sets breaks things.

![Diagram: Two clusters side by side. On a ROVS cluster the operator attaches a VNI through the containers API to the shared vpc-vlans physnet, and VMs use that physnet. On a RYO cluster the operator creates a VLAN attachment through the VPC API, an NNCP puts the trunk NIC into br-localnet, and VMs use that bridge.](../images/tutorials-README.drawio.svg)

[Download the diagram](../images/tutorials-README.drawio.svg) to open and edit it in draw.io. Bold: what each tutorial set relies on. Do not mix the sets.

1. ROVS tutorials (rovs/) run the operator in rovs mode
2. On ROVS the VLAN rides the containers-API attachment
3. RYO tutorials (ryo/) run the operator in unmanaged mode
4. On RYO the operator creates one VLAN attachment for each node

## Terms used on this page

- **ROVS:** Red Hat OpenShift Virtualization Service on IBM Cloud, a managed cluster whose workers are in IBM's account. The operator runs with `clusterMode: rovs`.
- **RYO:** roll your own, a cluster where you own the VPC account and the bare metal servers. The operator runs with `clusterMode: unmanaged`.
- **LocalNet:** an OVN-Kubernetes network that connects a VM straight to a VLAN on the worker's physical network.
- **NNCP:** NodeNetworkConfigurationPolicy, the resource that sets network configuration on worker nodes.
- **CUDN:** ClusterUserDefinedNetwork, the cluster-wide network that a LocalNet or Layer2 network is built from.

## Step 1: Find your cluster mode

The operator's config map holds the mode. Run the command with your kubeconfig context in `CTX`.

```bash
oc --context "$CTX" -n rovs-vpc-cni-lite get cm rovs-vpc-cni-lite \
  -o jsonpath='{.data.CLUSTER_MODE}{"\n"}'
```

The output is `rovs` on a ROVS cluster and `unmanaged` on a RYO cluster.

A ROVS cluster also shows LocalNet plumbing that the virtualization add-on created. The command lists the NNCPs.

```bash
oc --context "$CTX" get nncp
```

On a ROVS cluster the list holds `br-eth1` and `vpc-vlans`. A RYO cluster has neither.

## Step 2: Follow the matching set

| Your mode | Tutorials | Start with |
|---|---|---|
| ROVS | [`rovs/`](./rovs/00-prerequisites.md) | [Prepare a ROVS cluster for the VPC CNI operator](rovs/00-prerequisites.md) |
| RYO | [`ryo/`](./ryo/README.md) | [ROVS VPC CNI tutorials for clusters you own (RYO)](ryo/README.md) |

Table 1. Which tutorial set to follow.

The RYO tutorials are harmful on ROVS. They create an NNCP that puts the trunk NIC into `br-localnet`. On ROVS the add-on already owns `br-eth1` and the `vpc-vlans` bridge mapping. Your NNCP would claim `eth1`, because a NIC can be in only one OVS bridge, and would re-point the shared mapping. That breaks the LocalNet of every other tenant on the cluster. The RYO tutorials also use a `physicalNetworkName` for each CUDN and a VPC `VLANAttachment`. Neither applies on ROVS, which has no VPC VLAN attachment resource and where all LocalNet CUDNs share the `vpc-vlans` physical network.

## ROVS tutorials

Read them in order of the list. The file number sets the reading order only.

1. [Prepare a ROVS cluster for the VPC CNI operator](rovs/00-prerequisites.md)
2. [Give a ROVS LocalNet VM internet egress with VPC CNI](rovs/01-localnet-vm-egress.md)
3. [Route a ROVS Layer2 VM to the internet through a gateway](rovs/02-l2-gateway-egress.md)
4. [Test ROVS gateway pod and VM moves with VPC attachments](rovs/04-resilience.md)
5. [Route inbound traffic to a ROVS VM with a PAR](rovs/05-gateway-ingress-par.md)
6. [Give a ROVS VM its own public address with one-to-one NAT](rovs/09-one-to-one-nat.md)
7. [Expose a ROVS VM with a floating IP and a security group](rovs/06-vm-ingress-policy.md)
8. [Build ROVS topology variants with the VPC CNI operator](rovs/07-topology-variants.md)
9. [Connect ROVS VMs to another site with a VPC site VPN](rovs/10-site-vpn.md)
10. [Control VM traffic with the ROVS VPC CNI firewall](rovs/11-firewall.md)
11. [Monitor VM network traffic with flow monitoring on ROVS](rovs/11-flow-monitoring.md)
12. [Create a VPC load balancer for VMs on a ROVS cluster](rovs/12-load-balancer.md)
13. [Run one Active and one Standby site on ROVS clusters](rovs/13-multi-site.md)
14. [Capture VM packet headers with the ROVS VPC CNI console](rovs/14-traffic-capture.md)
15. [Alert on gateway and site link faults with ROVS VPC CNI](rovs/15-alerts.md)
16. [Trace a VM network path with the ROVS VPC CNI console](rovs/16-traceflow.md)
17. [Delete ROVS VPC CNI resources in the right order](rovs/08-teardown.md) removes what any of the tutorials above created.

## RYO tutorials

1. [Give a VM a floating IP on a LocalNet with ROVS VPC CNI](ryo/e2e-localnet-vvm-ping.md)
2. [Isolate two VMs on a Layer2 network with ROVS VPC CNI](ryo/e2e-t2-l2-east-west.md)
3. [Publish a VM on a public address with ROVS VPC CNI](ryo/e2e-t3-l2-gateway-par.md)
4. [Delete a VM and its VPC resources with ROVS VPC CNI](ryo/e2e-teardown.md)

## Related

- [Understand the VPC CNI operator and its architecture](../reference/overview.md)
- [Choose ROVS or RYO mode for the VPC CNI operator](../reference/dual-cluster-mode.md)
