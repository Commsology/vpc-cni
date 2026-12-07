# Connect VMs to IBM Cloud VPC with VPC CNI on ROVS

VPC CNI is a Kubernetes operator that gives OpenShift Virtualization VMs on bare metal ROVS clusters VPC subnets, VLANs, gateways and public addresses.

![Diagram: The VPC CNI operator in an OpenShift cluster on ROVS reads the LocalNet network and the VPCVirtualMachine, then creates a subnet and a VNI in the IBM Cloud VPC. The VM reaches its VNI over the VLAN. The gateway router pod reaches a floating IP, and the floating IP and the public gateway connect to the internet outside the VPC.](images/index.drawio.svg)

[Download the diagram](images/index.drawio.svg) to open and edit it in draw.io. Bold: the operator and the gateway it manages. Grey: networks and VMs you define.

1. The operator watches networks and VMs and calls the VPC API
2. The gateway gives Layer2 VMs a route to the VPC and the internet

## Terms used on this page

- **ROVS:** Red Hat OpenShift Virtualization Service on IBM Cloud, a managed cluster whose workers are in IBM's account.
- **RYO:** roll your own, a cluster where you own the VPC account and the bare metal servers.
- **LocalNet:** an OVN-Kubernetes network that connects a VM straight to a VLAN on the worker's physical network.
- **VPCNetworkGateway:** the operator's resource for a router pod. With an uplink it gives VMs access to the VPC. Without one it routes between Layer2 networks only.
- **VNI:** virtual network interface, the VPC resource that gives a VM its address in the VPC.

## What the operator does

The operator watches the cluster's user-defined networks and creates the VPC resources that each one needs: a subnet, a VNI for each VM and, in RYO mode, VLAN attachments. A `VPCNetworkGateway` adds an uplink, a floating IP and VPC routes, plus a router pod that provides NAT, DHCP and a firewall. The operator runs in two modes. In ROVS mode it attaches VNIs through the IBM Cloud containers API. In RYO mode it calls the VPC API directly.

## Explore the docs

- [Choose VPC CNI tutorials for your cluster mode](tutorials/README.md) lists every tutorial, ROVS first.
- [Prepare a ROVS cluster for the VPC CNI operator](tutorials/rovs/00-prerequisites.md) is the first ROVS tutorial.
- [Understand the VPC CNI operator and its architecture](reference/overview.md) describes the components and resources.
- [Choose ROVS or RYO mode for the VPC CNI operator](reference/dual-cluster-mode.md) explains how the two modes differ.
- [Trace VM traffic through the VPC CNI data path](reference/data-path.md) follows a packet from a VM to the VPC.
- [Look up VPC CNI annotations for LocalNet networks](reference/annotations-reference.md) lists the annotation keys.
- [Understand failover for VPC CNI network gateways](operations/gateway-failover.md) describes how the active gateway changes.
