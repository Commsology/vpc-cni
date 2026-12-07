# Give a ROVS LocalNet VM internet egress with VPC CNI

Create a LocalNet network and a VM on a ROVS cluster with VPC CNI, then confirm the VM reaches the internet through the subnet's public gateway.

By the end of this tutorial you will have:

- a LocalNet CUDN that the operator turned into a VPC subnet with a public gateway attached;
- a `VPCVirtualMachine` that the operator gave a virtual network interface, an IP address and DNS resolvers;
- a VNI attached to a worker through the containers API, which you read back with `ibmcloud ks vni ls`;
- proof from inside the guest that its traffic leaves through the public gateway.

The chain is: CUDN, VPC subnet, VNI, containers-API attachment, KubeVirt VM, egress through the subnet's public gateway. The tutorial uses only this project's custom resources.

![Diagram: A LocalNet CUDN on VLAN 310 creates the VPC subnet 172.22.194.0/26 in zone eu-de-3. The operator gives the VM a VNI with the address 172.22.194.4, attached over VLAN 310. The VM's traffic leaves through the subnet's public gateway to the internet.](../../images/01-localnet-vm-egress.drawio.svg)

[Download the editable diagram](../../images/01-localnet-vm-egress.drawio.svg). Grey labels exist before this tutorial. Bold labels are created here.

1. The LocalNet CUDN on VLAN 310 (step 2).
2. The VPC subnet that the operator creates from the CUDN, with the public gateway attached (step 2).
3. The VNI of the VM, with the address 172.22.194.4 (steps 3 and 4).
4. The VM, a `VPCVirtualMachine` (steps 3 to 5).

## Before you begin

- You finished [Prepare a ROVS cluster for the VPC CNI operator](./00-prerequisites.md). In particular, IAM grants a and b are in place, the values file sets `clusterMode: rovs`, and `nncp.enabled` is `false`.
- The operator runs in the namespace `rovs-vpc-cni-lite`.
- The variable `CTX` holds your kube context, as in step 1 of that page.
- A public gateway exists in your zone. Check with `ibmcloud is public-gateways | grep <zone>`.
- You have an SSH key pair. The public key goes into the VM.

The steps use these placeholders. Replace each one once and keep the value.

- `<VPC_ID>` is the ID of your VPC, and `<zone>` is the zone of your cluster.
- `<DEFAULT_SG_ID>` and `<DEFAULT_ACL_ID>` are the IDs of the security group and the network ACL for the subnet. The VPC's defaults work.
- `<PGW_ID>` is the ID of the public gateway in your zone.
- `<SUBNET_ID>` and `<CLUSTER_ID>` are the ID of the subnet that step 2 creates and the ID of the cluster.
- `<YOUR_PUBLIC_KEY>` is the text of your SSH public key, and `<KEY>` is the path to the private key.

## Terms used in this tutorial

- **CUDN:** ClusterUserDefinedNetwork. An OVN-Kubernetes object that defines a network for the namespaces that it selects.
- **LocalNet:** a CUDN topology that connects VMs to a physical VLAN. The VM then gets an address from a VPC subnet.
- **Physnet:** the name of the physical network in the OVN bridge mapping. On ROVS the platform provides one, `vpc-vlans`.
- **VLAN ID:** the VLAN that this network uses on the physnet. IDs run from 1 to 500 and are unique for each subnet.
- **VPC subnet:** an IP range in one zone of your VPC. The operator creates it from the CUDN annotations.
- **Public gateway:** a VPC resource that gives the servers of a subnet outbound access to the internet. It is outbound only.
- **VNI:** virtual network interface. A VPC resource that holds a MAC address and a reserved IP address.
- **Containers-API attachment:** how ROVS binds a VNI and a VLAN to a worker. It replaces the VPC VLAN-attachment resource, which does not exist on ROVS.
- **`VPCVirtualMachine`:** this operator's object for a VM. It creates the VNI and a KubeVirt `VirtualMachine`, and writes the MAC address, IP address and DNS into the VM's cloud-init.
- **cloud-init:** the program in the guest that configures it at first boot from data in the VM definition. The volume type is `cloudInitNoCloud`.
- **`runStrategy`:** the KubeVirt field that says when a VM runs. `Always` keeps it running.
- **`virtctl`:** the KubeVirt command line client. Here it opens an SSH session to the VM.

## Step 1: Pick a VLAN and a range that are free

VLAN IDs run from 1 to 500 and must be unique for each subnet. The range must lie inside an existing VPC address prefix of your zone. On a shared cluster, check what others use before you choose.

```bash
oc --context "$CTX" get clusteruserdefinednetwork -o json | \
  python3 -c "import sys,json;[print(c['metadata']['name'], c['spec']['network'].get('localnet',{}).get('vlan')) for c in json.load(sys.stdin)['items']]"
ibmcloud is subnets --vpc <VPC_ID>
ibmcloud is vpc-address-prefixes <VPC_ID>
```

The first command prints each CUDN with its VLAN. The second lists the CIDRs that subnets already use. The third lists the valid ranges for each zone. This tutorial uses VLAN `310` and the range `172.22.194.0/26`, inside the prefix `172.22.192.0/18` of zone `eu-de-3`. Replace them with your own free values wherever they appear.
<!-- ev: coordinates -->

## Step 2: Create the namespace and the LocalNet CUDN

The CUDN names the platform physnet and carries the annotations that tell the operator what to build in the VPC. Table 1 explains each annotation.

| Annotation | What it does |
|---|---|
| `vpc.rovs.ibm.com/cidr` | The range of the VPC subnet. |
| `vpc.rovs.ibm.com/vlan-id` | The VLAN of the subnet. It matches `spec.network.localnet.vlan.access.id`. |
| `vpc.rovs.ibm.com/security-group-ids` | The security group of the subnet's interfaces. |
| `vpc.rovs.ibm.com/acl-id` | The network ACL of the subnet. |
| `vpc.rovs.ibm.com/public-gateway-id` | The public gateway to attach. It gives the subnet outbound access to the internet. |

Table 1. The CUDN annotations used here.

In the spec, `physicalNetworkName: vpc-vlans` is the platform physnet. `ipam.mode: Disabled` turns off address management in OVN, because the VPC hands out the addresses. `vlan.mode: Access` puts the traffic of this network on the one VLAN in `access.id`.

Save this as `cudn.yaml`.

```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: demo-localnet
---
apiVersion: k8s.ovn.org/v1
kind: ClusterUserDefinedNetwork
metadata:
  name: demo-localnet-vlan310
  annotations:
    vpc.rovs.ibm.com/cidr: "172.22.194.0/26"
    vpc.rovs.ibm.com/vlan-id: "310"
    vpc.rovs.ibm.com/security-group-ids: "<DEFAULT_SG_ID>"
    vpc.rovs.ibm.com/acl-id: "<DEFAULT_ACL_ID>"
    vpc.rovs.ibm.com/public-gateway-id: "<PGW_ID>"
spec:
  namespaceSelector:
    matchExpressions:
      - key: kubernetes.io/metadata.name
        operator: In
        values: ["demo-localnet"]
  network:
    topology: Localnet
    localnet:
      role: Secondary
      physicalNetworkName: vpc-vlans
      ipam:
        mode: Disabled
      vlan:
        mode: Access
        access:
          id: 310
```

```bash
oc --context "$CTX" apply -f cudn.yaml
```

Wait for the subnet, then read its ID and status from the CUDN.

```bash
oc --context "$CTX" get clusteruserdefinednetwork demo-localnet-vlan310 \
  -o jsonpath='{.metadata.annotations.vpc\.rovs\.ibm\.com/subnet-id} {.metadata.annotations.vpc\.rovs\.ibm\.com/subnet-status}{"\n"}'
```

```text
02d7-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee available
```

Confirm in the VPC that the public gateway attached to the subnet.

```bash
ibmcloud is subnet <SUBNET_ID> --output json | python3 -c "
import sys,json;d=json.load(sys.stdin);print('rg :',d['resource_group']['name']);print('pgw:',(d.get('public_gateway') or {}).get('name','NONE'))"
```

```text
rg : Default
pgw: pgw-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee
```

The annotation `vpc.rovs.ibm.com/vlan-attachments` stays empty. That is correct on ROVS, because no VPC VLAN-attachment resource exists there.
<!-- ev: cudn-subnet -->

## Step 3: Create the VM

The `VPCVirtualMachine` names the CUDN under `networks` and holds a KubeVirt VM spec under `virtualMachineTemplate`. Three rules apply to the template.

- `spec.virtualMachineTemplate` holds the `VirtualMachine` spec only: `runStrategy`, `dataVolumeTemplates` and `template`. It is not a whole VM object with `apiVersion`, `kind` and `metadata`. The operator uses the field as the spec as it is. A nested object buries `runStrategy`, and KubeVirt rejects the VM with "RunStrategy must be specified".
- KubeVirt 1.7 has no `running: true`. Use `runStrategy: Always`.
- Include a `cloudInitNoCloud` volume. The operator writes the IP address, the gateway and the DNS into its `networkData`, and fills only a volume that already exists.

Keep the inline `userData` small. KubeVirt refuses inline cloud-init data over 2048 bytes. The refusal shows on the `VPCVirtualMachine` as phase `Failed`, even though the VM still gets its VNI and IP address.

The disk comes from the `fedora` data source in the namespace `openshift-virtualization-os-images`. Save this as `vm.yaml`.

```yaml
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCVirtualMachine
metadata:
  name: demo-localnet-vm
  namespace: demo-localnet
spec:
  networks:
    - name: vpcnet
      cudnRef: demo-localnet-vlan310
  virtualMachineTemplate:
    runStrategy: Always
    dataVolumeTemplates:
      - metadata:
          name: demo-localnet-vm-disk
        spec:
          sourceRef:
            kind: DataSource
            name: fedora
            namespace: openshift-virtualization-os-images
          storage:
            resources:
              requests:
                storage: 30Gi
    template:
      metadata:
        labels:
          kubevirt.io/domain: demo-localnet-vm
      spec:
        domain:
          cpu: { cores: 2 }
          memory: { guest: 4Gi }
          devices:
            disks:
              - name: rootdisk
                disk: { bus: virtio }
              - name: cloudinitdisk
                disk: { bus: virtio }
        terminationGracePeriodSeconds: 30
        volumes:
          - name: rootdisk
            dataVolume:
              name: demo-localnet-vm-disk
          - name: cloudinitdisk
            cloudInitNoCloud:
              userData: |
                #cloud-config
                user: fedora
                ssh_authorized_keys:
                  - <YOUR_PUBLIC_KEY>
                chpasswd:
                  expire: false
```

```bash
oc --context "$CTX" apply -f vm.yaml
```

Check that the VM object exists with `oc --context "$CTX" -n demo-localnet get vvm`. Step 4 reads its status.
<!-- ev: vm-shape -->

## Step 4: Check the attach through the operator and the containers API

Read the phase, the address and the attach state from the `VPCVirtualMachine`.

```bash
oc --context "$CTX" -n demo-localnet get vvm demo-localnet-vm \
  -o jsonpath='{.status.phase} {.status.networks[0].ip} {.status.networks[0].attached}{"\n"}'
```

```text
Ready 172.22.194.4 true
```

Then confirm the attach independently through the containers API. This check has no counterpart in RYO mode.

```bash
ibmcloud ks vni ls --cluster-id <CLUSTER_ID> | grep 310
```

```text
02d7-6f670e17-…  kube-…-00000281  172.22.194.4  02:00:01:C9:4A:4C  310  yes  no
```

The row shows the VNI ID, the worker, the address, the MAC address and the VLAN `310`. The `Floating` column is `yes` for the VNI of a VM: the attachment follows the VM when it live-migrates.
<!-- ev: vni-attach -->

## Step 5: Verify the data path from the guest

`virtctl` ignores `--context`, so use the scratch kubeconfig from step 1 of the prerequisites page. Run the commands in the guest over SSH.

```bash
export KUBECONFIG=/tmp/kc

virtctl -n demo-localnet ssh vm/demo-localnet-vm --username fedora \
  --identity-file <KEY> -t "-o" -t "StrictHostKeyChecking=no" \
  -c "ip -4 -br addr; ip route; resolvectl dns; ping -c 4 1.1.1.1"
```

```text
enp1s0           UP             172.22.194.4/26
default via 172.22.194.1 dev enp1s0 proto static metric 100
Link 2 (enp1s0): 161.26.0.7 161.26.0.8
64 bytes from 1.1.1.1: icmp_seq=1 ttl=57 time=12.4 ms
4 packets transmitted, 4 received, 0% packet loss
```

The guest holds the address `172.22.194.4/26`, uses `172.22.194.1` as its default gateway and uses the resolvers `161.26.0.7` and `161.26.0.8`. Four of four pings to `1.1.1.1` succeeded.

Next, confirm that the egress leaves through the public gateway and not through another path. The service at `1.1.1.1` reports the address that it sees.

```bash
virtctl -n demo-localnet ssh vm/demo-localnet-vm --username fedora --identity-file <KEY> \
  -c "curl -sS https://1.1.1.1/cdn-cgi/trace | grep -E '^(ip|loc)='"
```

```text
ip=203.0.113.227
loc=DE
```

The reported `ip` is the floating IP of the public gateway.
<!-- ev: data-path -->

## Fix problems

| Symptom | Cause | Fix |
|---|---|---|
| `CreateSubnet: user does not have access to selected resource group` | Viewer is missing on the resource group | Grant it, as in step 3 of the prerequisites page |
| `...permission to use default resource group` | `VPC_RESOURCE_GROUP_ID` is unset | Set `vpc.resourceGroupID`. The chart refuses to render without it |
| `Access denied … containers-kubernetes.cluster.operate` | The Operator role is missing | Grant it, as in step 3 of the prerequisites page |
| The subnet exists and `vlan-attachments` is empty | This is correct on ROVS | None |
| `Failed to ensure VLAN in PCI allowed list … bare metal server … cannot be found` | The operator build predates the ROVS-mode fix | Build and install the current operator |
| The VM is rejected with "RunStrategy must be specified" | A whole VM object sits in `virtualMachineTemplate` | Pass the spec contents only |
| The guest has an IP address and `ping 1.1.1.1` fails | The subnet has no public gateway | Set the `public-gateway-id` annotation, or the operator setting `VPC_PUBLIC_GATEWAY_ID` |
| Ping by IP address works and names do not resolve | The cloud-init has no resolvers | Check `resolvectl dns` in the guest. Install the current operator build |
| `virtctl` dials the wrong cluster | `virtctl` ignores `--context` | Use the scratch kubeconfig |

Table 2. Problems and fixes.

## Next steps

Clean up with [Delete ROVS VPC CNI resources in the right order](./08-teardown.md). It removes the VM, the CUDN and the subnet that this page created.

Next, [Route a ROVS Layer2 VM to the internet through a gateway](./02-l2-gateway-egress.md) puts a VM on a network with no VPC subnet behind a `VPCNetworkGateway`.

## Where these come from

- `pkg/rovs/client.go` and `pkg/annotations/keys.go` in the source files of this series for the ROVS attach model and the `vpc.rovs.ibm.com/*` annotations.
- IBM Cloud VPC public gateways: [https://cloud.ibm.com/docs/vpc?topic=vpc-about-public-gateways](https://cloud.ibm.com/docs/vpc?topic=vpc-about-public-gateways)
