# Look up VPC CNI annotations for LocalNet networks

This page lists every `vpc.rovs.ibm.com/` annotation that the VPC CNI reads or writes on a network, who sets it and what it does.

![Diagram: You set annotations on a LocalNet CUDN or UDN. The VPC CNI operator reads them and creates the VPC subnet, which uses the security groups, the network ACL and the public gateway that the annotations name. The operator then writes the subnet ID, status and VLAN attachments back to the network as annotations.](../images/annotations-reference.drawio.svg)

[Download the diagram](../images/annotations-reference.drawio.svg) to open and edit it in draw.io. Bold: the annotations and what they set. Grey: other VPC resources the subnet uses.

1. Admin-provided annotations: cidr, vlan-id, security-group-ids, acl-id
2. The subnet takes its range from cidr or adopts existing-subnet-id
3. The VNIs under the network use these security groups
4. Operator-managed annotations are read-only

## Terms used in this page

- **VPC CNI**: the Kubernetes operator in the source files of this series. It creates the IBM Cloud VPC resources that a LocalNet network needs.
- **CUDN**: ClusterUserDefinedNetwork, the cluster-scoped OVN-Kubernetes network resource. A UDN (UserDefinedNetwork) is the namespaced version. The operator treats both the same way.
- **LocalNet**: an OVN-Kubernetes network topology that bridges a pod or VM network to a physical VLAN.
- **VLAN attachment**: the VPC resource that connects a VLAN on a bare metal server to a VPC subnet.
- **VNI**: virtual network interface, the VPC resource that holds a MAC address, a reserved IP and security groups for one VM interface.
- **Admin-provided annotation**: an annotation you set.
- **Operator-managed annotation**: an annotation the operator writes. Treat it as read-only.
- **NNCP**: NodeNetworkConfigurationPolicy, the NMState resource the operator can create to set an OVN bridge mapping on the workers.
- **VPCVirtualMachine**: the custom resource that creates a VM with VPC networking. It replaces VM annotations as the way to request a floating IP or a security group.

## How the operator uses annotations

All annotations on this page share the prefix `vpc.rovs.ibm.com/`. The operator acts on a LocalNet network only if the network carries at least one annotation with this prefix. A LocalNet network with none is left alone, so networks that belong to other teams on a shared cluster are not touched. A network with some annotations but not all required ones gets a `MissingAnnotation` warning event, and the operator waits until you add the missing one.

A Layer2 network needs no VPC resources and takes no annotations.

The VPC ID, zone, region and resource group are not set on the network. The operator reads them from its own settings (`VPC_ID`, `VPC_ZONE`, `VPC_REGION` and `VPC_RESOURCE_GROUP_ID`).

## CUDN and UDN annotations

Annotations control how the operator creates VPC subnets, VLAN attachments and the bridge mapping for a LocalNet network.

### Admin-provided (required)

| Annotation | Type | Description | Example |
|---|---|---|---|
| `vpc.rovs.ibm.com/cidr` | `string` | IPv4 CIDR block for the VPC subnet. It must not overlap with existing subnets in the VPC. | `"10.240.64.0/24"` |
| `vpc.rovs.ibm.com/vlan-id` | `string` | VLAN ID for OVN LocalNet segmentation. Each network uses a unique VLAN ID within the cluster. | `"100"` |
| `vpc.rovs.ibm.com/security-group-ids` | `string` | Comma-separated VPC security group IDs for the virtual network interfaces under this network. | `"r006-sg1,r006-sg2"` |
| `vpc.rovs.ibm.com/acl-id` | `string` | Network ACL ID for the VPC subnet. It controls inbound and outbound traffic at the subnet level. | `"r006-acl-5678..."` |

### Admin-provided (optional)

| Annotation | Type | Description | Example |
|---|---|---|---|
| `vpc.rovs.ibm.com/existing-subnet-id` | `string` | ID of a VPC subnet the operator adopts read-only instead of creating one. With this set, only `vlan-id` is required, and the operator takes the CIDR from the subnet. The subnet must be in the operator's VPC and zone, or the operator writes `subnet-error`. | `"02h7-abcd1234-..."` |
| `vpc.rovs.ibm.com/public-gateway-id` | `string` | ID of a public gateway to attach to the new subnet for outbound internet access. It overrides the operator-wide `VPC_PUBLIC_GATEWAY_ID`. With neither set, no public gateway is attached. | `"r006-pgw-..."` |
| `vpc.rovs.ibm.com/zone` | `string` | The VPC zone. The operator takes the zone from `VPC_ZONE`. | `"us-south-1"` |
| `vpc.rovs.ibm.com/vpc-id` | `string` | The VPC ID. The operator takes the VPC from `VPC_ID`. | `"r006-abc12345-..."` |

### Operator-managed (read-only)

The operator writes these during reconciliation. Do not change them by hand.

| Annotation | Type | Description | Example |
|---|---|---|---|
| `vpc.rovs.ibm.com/subnet-id` | `string` | ID of the VPC subnet. | `"02h7-abcd1234-..."` |
| `vpc.rovs.ibm.com/subnet-name` | `string` | Name of the VPC subnet. The operator builds it from the cluster and network names, in the form `rovs-<cluster>-<network>`. | |
| `vpc.rovs.ibm.com/subnet-status` | `string` | State of the subnet: `active`, `pending` or `error`. | `"active"` |
| `vpc.rovs.ibm.com/subnet-error` | `string` | The reason a subnet could not be created or adopted, for example a CIDR mismatch. | |
| `vpc.rovs.ibm.com/subnet-adopted` | `string` | `"true"` when the operator adopted a subnet it did not create. The operator never deletes an adopted subnet. | `"true"` |
| `vpc.rovs.ibm.com/subnet-delete-attempts` | `string` | How many times deleting the network has waited for the subnet's active reserved IPs to clear. | `"3"` |
| `vpc.rovs.ibm.com/vlan-attachments` | `string` | Bare metal node names mapped to VLAN attachment IDs, in the form `node1:att-id-1,node2:att-id-2`. | `"bm-worker-1:0727-aaa...,bm-worker-2:0727-bbb..."` |
| `vpc.rovs.ibm.com/nncp-name` | `string` | Name of the NNCP the operator created for the OVN bridge mapping. | |

## Example: a reconciled CUDN

The following CUDN shows the annotations after the operator has reconciled it. Comments mark who sets each group.

```yaml
apiVersion: k8s.ovn.org/v1
kind: ClusterUserDefinedNetwork
metadata:
  name: tenant-network
  annotations:
    # Admin-provided
    vpc.rovs.ibm.com/cidr: "10.240.64.0/24"
    vpc.rovs.ibm.com/vlan-id: "100"
    vpc.rovs.ibm.com/security-group-ids: "r006-sg-aaa,r006-sg-bbb"
    vpc.rovs.ibm.com/acl-id: "r006-acl-ccc"
    # Operator-managed (read-only)
    vpc.rovs.ibm.com/subnet-id: "02h7-subnet-ddd"
    vpc.rovs.ibm.com/subnet-status: "active"
    vpc.rovs.ibm.com/vlan-attachments: "bm-worker-1:0727-att-eee,bm-worker-2:0727-att-fff"
spec:
  topology: LocalNet
  network:
    localNet:
      subnets:
        - cidr: "10.240.64.0/24"
```

## VirtualMachine annotations

The operator no longer annotates VirtualMachines. The earlier operator used a mutating webhook that wrote `fip`, `vni-id`, `mac-address`, `reserved-ip`, `reserved-ip-id`, `fip-id` and `fip-address` annotations. This operator removed the webhook. A VM with VPC networking is created through a `VPCVirtualMachine` instead:

- `spec.networks[].cudnRef` names the LocalNet CUDN to attach to. The operator reads the subnet, VLAN and VPC from that CUDN's annotations.
- `spec.networks[].floatingIP: true` requests a floating IP for that interface.
- `spec.networks[].securityGroups` lists VPC security group IDs for that interface.
- `spec.networks[].ipConfig` sets automatic or static addressing.
- The operator generates the KubeVirt VM with the MAC address and IP injected, and reports each network's VNI name, MAC, IP and floating IP in `status.networks`.

## Where these come from

- `pkg/annotations/keys.go` in the source files of this series: every key on this page and which are required.
- `pkg/controller/cudn/reconciler.go` and `pkg/controller/network/helpers.go`: the opt-in rule, the adopt mode and the subnet annotations.
- `api/v1alpha1/vpcvirtualmachine_types.go`: the `VPCVirtualMachine` fields.

## Next steps

- [Choose VPC CNI tutorials for your cluster mode](../tutorials/README.md): step-by-step guides that create VMs with VPC networking.
- [Understand how the VPC CNI operator reconcilers work](operator-internals.md): how the operator uses these annotations.
