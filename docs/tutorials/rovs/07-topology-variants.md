# Build ROVS topology variants with the VPC CNI operator


Run five smaller variants of the ROVS topologies: an internal router, a dual-homed VM, a UserDefinedNetwork, an adopted subnet and gateway DHCP.

Time: 2 hours. The five steps are independent, so run only the ones you need. By the end of this tutorial you will have:

- an internal-only gateway that routes between two Layer2 segments and has no VPC resources;
- a VM with a Layer2 and a LocalNet interface and exactly one default route;
- the error that OVN returns when you ask for a UserDefinedNetwork with the `Localnet` topology;
- a CUDN on a subnet that you created by hand, which the operator does not delete;
- a VM that gets its address and DNS servers from the gateway's DHCP server.

![Diagram: Variants in the cluster: an internal router between a red and a blue VM; a dual-homed VM whose LocalNet side has a VNI in the VPC; a VM VNI on an adopted subnet; and a gateway whose DHCP server addresses a VM.](../../images/07-topology-variants.drawio.svg)

The diagram shows the variants that create something. Callout 1 is the internal router with two VMs (step 1). Callout 2 is the dual-homed VM and its VNI (step 2). Callout 4 is the VM VNI on the adopted subnet (step 4). Callout 5 is the gateway with DHCP and its VM (step 5). Step 3 has no picture, because OVN rejects the object. All labels are bold because every item is created here. [Download the editable diagram](../../images/07-topology-variants.drawio.svg).

## Before you begin

- [Prepare a ROVS cluster for the VPC CNI operator](00-prerequisites.md) is done.
- You know the stacks from [Give a ROVS LocalNet VM internet egress with VPC CNI](01-localnet-vm-egress.md) and [Route a ROVS Layer2 VM to the internet through a gateway](02-l2-gateway-egress.md). The variants reuse their CUDNs, VMs and static cloud-init addressing.
- `$CTX` is your `oc` context, `<VPC_ID>` is the ID of the VPC and `<ZONE>` is its zone.

## Terms used in this tutorial

- **Internal router:** a `VPCNetworkGateway` with no `spec.uplink`. It routes between segments and creates no VNI, floating IP or VPC route.
- **CUDN:** `ClusterUserDefinedNetwork`, the cluster-wide OVN network object.
- **UDN:** `UserDefinedNetwork`, the namespace-scoped OVN network object.
- **Layer2 segment:** an OVN network between VMs. It creates no VPC resource.
- **LocalNet:** an OVN network bridged to a VLAN of the VPC. Its VMs get a VNI.
- **VNI:** virtual network interface, the VPC object that holds a MAC address and a reserved IP address.
- **Adopted subnet:** an existing VPC subnet that the operator uses read-only, because the CUDN carries the annotation `vpc.rovs.ibm.com/existing-subnet-id`.
- **dnsmasq:** the DHCP and DNS program that runs in the router pod.
- **DHCP option 6:** the DHCP field that carries DNS server addresses.
- **`VPCVirtualMachine` (`vvm`):** the custom resource that creates a VM together with its VNIs.

## Step 1: Route between two segments with an internal router

An internal router needs no VPC uplink and no containers-API attachment, so it is the one gateway shape that needs no IAM grant (c). Create two Layer2 CUDNs, one router and a VM on each segment.

```yaml
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata:
  name: nrt-t10a-router
  namespace: nrt-t10a
spec:
  networks:
    - name: nrt-t10a-red
      kind: ClusterUserDefinedNetwork
      address: 10.71.0.1/24
    - name: nrt-t10a-blue
      kind: ClusterUserDefinedNetwork
      address: 10.72.0.1/24
```

The spec has no `uplink` stanza. Create the VMs at `10.71.0.10` (gateway `10.71.0.1`) and `10.72.0.10` (gateway `10.72.0.1`), both with the Layer2 static addressing of tutorial 02, step 3. Neither VM has a VPC-routable address, and there is no floating IP to forward through. To read results, use cloud-init `runcmd` to run the tests at boot and write the output to a file, or attach one VM to a LocalNet as in step 2.

From the red VM, run:

```bash
ping -c4 10.72.0.10
ping -c4 1.1.1.1
```

The first ping gets 4 of 4 replies, routed between the segments. The second gets none, because the router has no uplink. The gateway was `Ready` with `uplinkVNIID` and `uplinkAttached` empty, the router pod held `net1 10.71.0.1/24` and `net2 10.72.0.1/24`, and no VNI or cluster attachment existed.
<!-- ev: t10a -->

## Step 2: Attach a VM to a Layer2 segment and a LocalNet

A VM with two interfaces of different kinds gets a VNI and a containers-API attachment for the LocalNet side only. The Layer2 side gets a generated MAC address. The VM must have one default route: the LocalNet side supplies it from the VPC subnet. Do not set `gateway` on the Layer2 entry, because two default routes make egress non-deterministic.

```yaml
spec:
  networks:
    - name: vpcnet
      cudnRef: nrt-t10b-vlan312
    - name: l2net
      cudnRef: nrt-t10b-l2
      ipConfig:
        mode: static
        address: "10.73.0.10"
        prefixLength: 24
```

In the guest, run:

```bash
ip -4 -br addr
ip route
ping -c4 1.1.1.1
ping -c4 <other L2 VM>
```

The guest shows two interfaces with the right addresses and exactly one default route, via the LocalNet gateway. In one run the VNI address was `172.22.194.197`, the Layer2 address was `10.76.0.20/24` with no VNI, the default route was `via 172.22.194.193 dev enp1s0`, `ping 1.1.1.1` returned 3 of 3 through the LocalNet public gateway, `ping 10.76.0.1` returned 3 of 3 on the segment, and `google.com` resolved. This VM is also a convenient jump host for step 1.
<!-- ev: t10b -->

## Step 3: Check that a UDN cannot be a LocalNet

A namespace-scoped `UserDefinedNetwork` with the `Localnet` topology would have the operator create a subnet for one namespace. Apply it to see the result.

```yaml
apiVersion: k8s.ovn.org/v1
kind: UserDefinedNetwork
metadata:
  name: nrt-t10c-localnet
  namespace: nrt-t10c
  annotations:
    vpc.rovs.ibm.com/cidr: "<free CIDR>"
    vpc.rovs.ibm.com/vlan-id: "<free VLAN>"
    vpc.rovs.ibm.com/security-group-ids: "<SG>"
    vpc.rovs.ibm.com/acl-id: "<ACL>"
    vpc.rovs.ibm.com/public-gateway-id: "<PGW>"
spec:
  topology: Localnet
  localnet:
    role: Secondary
    physicalNetworkName: vpc-vlans
    ipam: { mode: Disabled }
    vlan:
      mode: Access
      access: { id: <VLAN> }
```

OVN rejects the object:

```text
spec.topology: Unsupported value: "Localnet": supported values: "Layer2", "Layer3"
```
<!-- ev: t10c -->

`Localnet` is available only on a `ClusterUserDefinedNetwork` in OVN on OpenShift 4.21. The UDN reconciler's LocalNet path therefore cannot be reached through a real UDN. For a LocalNet in one namespace, use a CUDN with a `namespaceSelector` that selects that namespace, as tutorial 01 does. A Layer2 UDN is valid, but it creates no VPC resources.

## Step 4: Adopt an existing subnet

The annotation `existing-subnet-id` makes the operator use a subnet read-only instead of creating one. Deleting the CUDN must not delete that subnet. Create a subnet by hand.

```bash
SUBNET=$(ibmcloud is subnet-create nrt-t10d-manual <VPC_ID> --zone <ZONE> \
  --ipv4-cidr-block <free CIDR> --output json | python3 -c "import sys,json;print(json.load(sys.stdin)['id'])")
```

Annotate the CUDN with `vpc.rovs.ibm.com/existing-subnet-id: "$SUBNET"` and with `vlan-id` only. The CIDR, security group and ACL come from the adopted subnet. Read the CUDN's annotations. Create a VM on it. Then delete the CUDN and check the subnet:

```bash
ibmcloud is subnet $SUBNET | head -3
ibmcloud is subnet-delete $SUBNET -f
```

The CUDN shows `subnet-adopted: "true"` with its `cidr` filled in from the subnet, and the VM gets an address from that subnet. After the CUDN is deleted, the first command still shows the subnet, `available`, because the operator does not destroy infrastructure it did not create. The second command removes it.
<!-- ev: t10d -->

## Step 5: Give VMs addresses with the gateway's DHCP server

The router pod can run dnsmasq for its segments. This replaces the static cloud-init addressing of the other tutorials.

```yaml
spec:
  dhcp:
    enabled: true
    leaseTime: 1h
  networks:
    - name: nrt-t10e-l2
      kind: ClusterUserDefinedNetwork
      address: 10.74.0.1/24
      dhcp:
        range:
          start: "10.74.0.100"
          end: "10.74.0.200"
```

Create the VM without `ipConfig`, so that no static address is injected. Read the lease file in the router pod:

```bash
oc --context "$CTX" -n <ns> exec vng-<name> -- cat /var/lib/misc/dnsmasq.leases
```

The lease file lists the VM's address from the range. In one run the guest got `10.75.0.113`, a default route via `10.75.0.1` and no cloud-init network data. The router defaults DHCP option 6 to the DNS servers it knows, and `spec.dhcp.dns.nameservers` overrides them. A DHCP guest has no other source of DNS servers, because the operator writes resolvers into cloud-init only when it writes network data. The guest showed `Link 2 (enp1s0): 161.26.0.7 161.26.0.8`.
<!-- ev: t10e -->

If the guest gets an address but cannot resolve names, check that the operator version sends option 6.

## If it fails

- **The gateway reports a floating IP that the VPC did not bind.** Check the floating IP's own `target`, not the VNI's `floating_ips`, which the API leaves empty even when the floating IP is attached:

  ```bash
  ibmcloud is floating-ip <FIP_ID> --output json | python3 -c "
  import sys,json; t=json.load(sys.stdin)['target']; print(t['resource_type'], t['id'])"
  ```

  A bound floating IP prints `virtual_network_interface` and the VNI's ID.
- **Egress fails right after the operator and the router pod restart.** Wait and test again. A floating IP that was bound correctly sourced egress after the router pod was deleted and recreated.

## Next steps

Delete the VMs, gateways and CUDNs that you created, and the subnet from step 4 if the delete in that step did not run. To remove the rest, follow [Delete ROVS VPC CNI resources in the right order](08-teardown.md).

## Where these come from

- Annotation schemas: [Look up VPC CNI annotations for LocalNet networks](../../reference/annotations-reference.md)
- Dual cluster mode: [Choose ROVS or RYO mode for the VPC CNI operator](../../reference/dual-cluster-mode.md)
