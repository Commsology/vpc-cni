# Trace VM traffic through the VPC CNI data path

Traffic between a KubeVirt VM and the IBM Cloud VPC crosses an OVN bridge, a physical OVS bridge and a VLAN. This page traces each hop in both directions.

![Diagram: A frame goes from the KubeVirt VM through OVN br-int, the physical OVS bridge, which adds a VLAN tag, and the PCI uplink to the VNI in the VPC fabric. A floating IP does one-to-one NAT between the VNI and the internet. The inbound path runs in reverse.](../images/data-path.drawio.svg)

[Download the diagram](../images/data-path.drawio.svg) to open and edit it in draw.io. Bold: the five hops of the outbound path. The inbound path runs in reverse.

1. VM sends a frame on its LocalNet interface
2. br-int hands it to the physical bridge
3. The bridge tags it with the CUDN's VLAN ID
4. The uplink puts it on the VPC fabric
5. The fabric matches the MAC to the VNI and routes it

## Terms used in this page

- **KubeVirt VM**: a virtual machine that runs inside the OpenShift cluster, on a bare metal worker.
- **LocalNet**: an OVN-Kubernetes network topology that bridges a VM network to a physical VLAN. A CUDN (ClusterUserDefinedNetwork) of this topology holds the VLAN ID.
- **`br-int`**: the OVN integration bridge on each worker. The VM's virtual interface plugs into it.
- **Localnet port**: the port on `br-int` that leads to the physical network, through patch ports to the physical OVS bridge.
- **Physical OVS bridge**: the Open vSwitch bridge that tags frames with a VLAN ID on the way out and removes the tag on the way in.
- **PCI uplink**: the bare metal server's physical network interface.
- **VPC fabric**: the IBM Cloud VPC network that the uplink connects to.
- **VNI**: virtual network interface, the VPC resource that holds a MAC address, a reserved IP and security groups for one VM interface.
- **VLAN attachment**: the VPC resource that connects a VLAN on a bare metal server to a VPC subnet. On ROVS clusters the VLAN travels with the containers API attachment of the VNI instead.
- **Reserved IP**: the private address that the VPC reserves on a subnet for a VNI.
- **Floating IP**: a public IPv4 address that the VPC maps one-to-one to a VNI's reserved IP.

## Outbound path: VM to VPC

When a VM sends a packet to another VPC resource, or to the internet through a floating IP, the frame crosses these hops:

| Hop | Component | What happens |
|---|---|---|
| 1 | KubeVirt VM | Sends a frame with the VPC-assigned MAC address on its LocalNet interface. |
| 2 | OVN `br-int` | Receives the frame. The localnet port sends it through patch ports to the physical OVS bridge. |
| 3 | Physical OVS bridge | Tags the frame with the CUDN's VLAN ID. This is the value of the annotation `vpc.rovs.ibm.com/vlan-id`, and it matches the VLAN of the VPC attachment for the node. |
| 4 | PCI uplink | Puts the VLAN-tagged frame onto the VPC fabric. |
| 5 | VPC fabric | Matches the source MAC address to the VNI, applies the VNI's security group rules, and routes the packet to its destination: another VPC resource, a gateway, or the internet through a floating IP. |

## Inbound path: VPC to VM

When traffic reaches the VM from the VPC, the hops run in reverse:

| Hop | Component | What happens |
|---|---|---|
| 1 | VPC fabric | Routes the packet to the VM's reserved IP address, which belongs to the VNI. |
| 2 | VLAN attachment | The fabric delivers the frame to the bare metal node for the matching VLAN ID and subnet. |
| 3 | Physical OVS bridge | Receives the tagged frame, removes the VLAN tag and forwards it to the OVN bridge. |
| 4 | OVN `br-int` | Receives the frame on the localnet port and delivers it to the VM's virtual interface by destination MAC. |
| 5 | KubeVirt VM | Receives the frame. |

## Floating IP path

When a VM has a floating IP, internet traffic takes one more step.

Inbound, from the internet to the VM:

1. An external client sends a packet to the floating IP address.
2. The VPC's internet gateway does one-to-one NAT from the floating IP to the reserved IP.
3. The packet follows the normal inbound path.

Outbound, from the VM to the internet:

1. The VM sends a packet to an internet destination.
2. The VPC fabric routes it through the VNI's floating IP.
3. One-to-one NAT replaces the reserved IP with the floating IP as the source address.
4. The packet leaves through the VPC internet gateway.

You request a floating IP for an interface with `floatingIP: true` on the `VPCVirtualMachine` network entry.

## MAC address as identity anchor

The MAC address links the VM inside the cluster to the VNI in the VPC:

1. The VPC creates a unique MAC address when the VNI is created.
2. The operator reads that MAC address from the VPC API response.
3. The operator generates the KubeVirt VM from the `VPCVirtualMachine` and writes the MAC address into the VM's interface spec.
4. When the VM boots, it uses that MAC address on its LocalNet interface.
5. The VPC fabric sees the MAC address on the VLAN attachment, finds the matching VNI, and applies its security groups and routing.

The earlier operator wrote the MAC address with a mutating webhook. This operator has no webhook.

## IP address assignment

The VM's private IP comes from the VNI's reserved IP, by one of two routes:

1. **Cloud-init.** The operator injects the reserved IP into the VM's cloud-init `networkData`, so the VM configures a static IP on first boot. It also injects DNS server addresses, taken from `VPC_DNS_SERVERS` or the VPC's own resolver. LocalNet runs with IPAM disabled, so without them the guest boots with no resolver: IP traffic works and name resolution does not.
2. **DHCP.** The VPC's binding of MAC address to reserved IP lets the VM take its address by DHCP when cloud-init is not used.

## Live migration data path

During KubeVirt live migration, the data path changes in one place only:

1. Before migration, VM traffic flows through the VLAN attachment on node A.
2. During migration, memory pages are copied to node B. Node B already has an attachment for this CUDN, because the node reconciler created it.
3. After migration, the VNI floats from node A's attachment to node B's.
4. Traffic flows through node B with the same MAC address, the same IP and the same floating IP.

`allow_to_float: true` on the VLAN attachment and `auto_delete: false` on the VNI make this work.

## Settings that enable this design

| Setting | Where | Why |
|---|---|---|
| `enable_infrastructure_nat: true` | VNI created for a `VPCVirtualMachine` | The VM uses the VNI's own IP and MAC address, so the VPC fabric handles routing, gateway and DHCP for it. |
| `allow_ip_spoofing: false` | VNI created for a `VPCVirtualMachine` | The VM never sends traffic from other IPs. The VPC API rejects spoofing on while infrastructure NAT is off. |
| `auto_delete: false` | VNI | The VNI survives live migration. |
| `allow_to_float: true` | VLAN attachment | The VNI can float between nodes. |
| `interface_type: "vlan"` | VLAN attachment | The attachment is software-defined and dynamic. |
| Matching VLAN ID | CUDN annotation and VLAN attachment | Connects the OVN LocalNet to the VPC subnet. |

The `VirtualNetworkInterface` resource defaults to `allowIPSpoofing: true` and `enableInfrastructureNat: false`. The code comment says these defaults suit carrier and router VNIs, not VM endpoints.

## Where these come from

- `pkg/controller/vpcvm/reconciler.go`: the VNI settings, MAC and IP injection, and DNS servers.
- `api/v1alpha1/vni_types.go` and `vlanattachment_types.go`: the defaults.
- `pkg/vpc/client.go`: the rule that spoofing is false when infrastructure NAT is off.

## Next steps

- [Understand how the VPC CNI operator reconcilers work](operator-internals.md): how reconcilers manage these resources.
