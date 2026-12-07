# ROVS VPC CNI tutorials for clusters you own (RYO)

Four tutorials for a cluster where you own the VPC account and bare metal servers, set as `clusterMode: unmanaged`. The operator calls the VPC API directly.

RYO means that the VPC account and the bare metal servers are yours. ROVS means the managed Red Hat OpenShift Virtualization Service, where the workers are in IBM's account. The two modes differ, so check which one your cluster is on before you start. [Choose VPC CNI tutorials for your cluster mode](../README.md) shows how.

![Diagram: On a RYO cluster the operator calls the VPC API to create a VNI with a VLAN attachment, a floating IP and a security group. A VM on a Layer2 network reaches the VPCNetworkGateway, whose uplink connects to the VNI, then the floating IP, then the internet.](../../images/ryo-README.drawio.svg)

[Download the diagram](../../images/ryo-README.drawio.svg) to open and edit it in draw.io. Bold: resources the four tutorials create. Grey: VPC resources the operator makes for them.

1. The operator calls the VPC API directly
2. The VM of the LocalNet and Layer2 tutorials
3. The gateway of the public-address tutorial

## Explore the tutorials

| Tutorial | What it builds |
|---|---|
| [Give a VM a floating IP on a LocalNet with ROVS VPC CNI](e2e-localnet-vvm-ping.md) | A VM on a LocalNet with a VPC interface, reserved IP, floating IP, security group and policy |
| [Isolate two VMs on a Layer2 network with ROVS VPC CNI](e2e-t2-l2-east-west.md) | Two VMs on a Layer2 segment with no VPC resources, and a policy between them |
| [Publish a VM on a public address with ROVS VPC CNI](e2e-t3-l2-gateway-par.md) | A Layer2 VM behind a gateway with a public address range |
| [Delete a VM and its VPC resources with ROVS VPC CNI](e2e-teardown.md) | The delete order that releases every VPC resource |

Table 1. The RYO tutorials.

The cluster names, IDs and addresses in these tutorials come from a cluster that no longer exists. Use your own values. The procedure applies to any RYO cluster.

## Do not follow these tutorials on ROVS

On ROVS, use the tutorials in [`../rovs/`](../rovs/), starting with [Prepare a ROVS cluster for the VPC CNI operator](../rovs/00-prerequisites.md). The differences change what works. Table 2 lists them.

| These tutorials | On ROVS |
|---|---|
| Create an NNCP that puts the trunk NIC into `br-localnet` | This harms the cluster. The add-on owns `br-eth1` and the `vpc-vlans` mapping. Your NNCP would claim `eth1` and break the LocalNet of other tenants |
| Use a `physicalNetworkName` for each CUDN | The name must be the shared `vpc-vlans` |
| Create a VPC `VLANAttachment` for each node | No such resource exists. The VLAN rides a containers-API attachment |
| Set `running: true` in the VM spec | KubeVirt 1.7.x, the version on ROVS, rejects it. Use `runStrategy: Always`, as these tutorials do |
| Fix "no egress" by adding a public gateway | This is right for VM interfaces and wrong for gateway uplinks. Gateway uplinks need `uplink.floatingIP.enabled: true` |

Table 2. Differences between these tutorials and ROVS.

These tutorials do not cover the IAM prerequisites that a managed cluster needs. Steps 3 and 4 of [Prepare a ROVS cluster for the VPC CNI operator](../rovs/00-prerequisites.md) lists them.
