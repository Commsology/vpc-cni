# Publish a VM on a public address with ROVS VPC CNI

Put a VM on a private Layer2 network behind a VPCNetworkGateway, publish its port 443 on a public address range address with DNAT, and test traffic in and out.

This tutorial is for clusters you own, in `clusterMode: unmanaged` (RYO). Do not follow it on a managed ROVS cluster. [Prepare a ROVS cluster for the VPC CNI operator](../rovs/00-prerequisites.md) lists the differences.

By the end of this tutorial you will have:

- a security group attached to exactly one VPC interface, the gateway's uplink;
- a VM on a private Layer2 network that owns no VPC resource;
- a gateway with an uplink interface, a reserved IP, a public address range, an ingress routing table, a router pod, SNAT for outbound traffic and DNAT for port 443;
- a passing outbound ping and a passing inbound request on the public address;
- a policy on the private segment, and a gateway delete that removes every VPC resource it made.

![Diagram: Traffic from the internet on TCP 443 reaches a public address range, which the VPC ingress routing table sends to the uplink interface 10.51.51.5 in the uplink subnet on VLAN 302. The router pod vng-e2e-t3-gw receives it on net1 and sends it by DNAT to the VM at 10.223.0.10 on the Layer2 network e2e-t3-l2. Outbound traffic from the VM leaves by SNAT through the public gateway. The security group e2e-t3-gw-sg is on the uplink interface.](../../images/e2e-t3-l2-gateway-par.drawio.svg)

[Download the diagram](../../images/e2e-t3-l2-gateway-par.drawio.svg) to open and edit it in draw.io. Grey labels existed before this tutorial. Bold labels are created here.

1. The security group `e2e-t3-gw-sg` on the gateway's uplink interface (step 1).
2. The uplink subnet and the Layer2 network (step 2).
3. The VM on the Layer2 network (step 3).
4. The router pod `vng-e2e-t3-gw`, with SNAT and DNAT (step 4).
5. The uplink virtual network interface and its reserved IP (step 4).
6. The public address range, a `/32` (step 4).
7. The VPC ingress routing table, which sends the range to the uplink interface (step 4).

## Before you begin

- You finished the setup of [Give a VM a floating IP on a LocalNet with ROVS VPC CNI](e2e-localnet-vvm-ping.md): the operator is deployed from `main`, the NNCP is on, `useMultiNetworkPolicy: true` is set, a `fedora` `DataSource` exists, and `virtctl` is on your path.
- A free VLAN ID, here `302`, and a free address prefix for the uplink subnet, here `10.51.51.0/24`. Create the prefix first:

  ```bash
  ibmcloud is vpc-address-prefix-create e2e-t3-prefix <vpc-id> <zone> 10.51.51.0/24
  ```

- The chart feature `gatewayScc` is on. It is the default. The operator then creates the `vng-router` service account and its SCC role binding in the gateway namespace.
- The operator build adds the public address range address to the router's uplink attachment. Step 4 shows how to check it. Without it, inbound traffic on the public address never reaches the router pod.
- `<vpc-id>`, `<zone>`, `<resource-group-id>`, `<acl-id>` and `<sg-id>` are the VPC ID, the zone, the resource group ID, the network ACL ID and the ID of the security group from step 1. `--context <context>` is the kube context.

## Terms used in this tutorial

- **`VPCNetworkGateway` (VNG):** the operator's resource for a combined gateway and router. It owns the uplink interface, the public address range, the routes, the router pod, NAT, DHCP and the firewall.
- **Uplink VNI:** the virtual network interface that connects the gateway to the VPC. The operator runs it with infrastructure NAT off, so traffic for the public address arrives with the public address as its destination.
- **Public address range (PAR):** a block of public IP addresses that the VPC routes to a target. Here it is one address, a `/32`. A prefix length from `/28` to `/32` is supported.
- **Ingress routing table:** the VPC routing table that sees traffic arriving from the internet. The operator makes one with `route-internet-ingress` and a next hop of the uplink's reserved IP.
- **Router pod:** the pod `vng-<gateway name>`. It uses `nft` to translate addresses and it forwards between the uplink and the Layer2 network.
- **SNAT and DNAT:** source and destination address translation. SNAT here translates the VM's outbound packets. DNAT sends TCP 443 on the public address to the VM.
- **Multus attachment:** the pod annotation `k8s.v1.cni.cncf.io/networks` that attaches secondary networks. OVN port security drops frames whose addresses are not in the attachment's `ips`.
- **Layer2 network and LocalNet network:** OVN-Kubernetes secondary networks. The Layer2 network is a private overlay. The LocalNet network bridges to the VLAN of the uplink subnet.
- **Security group (SG), CUDN, `MultiNetworkPolicy`:** as in [Give a VM a floating IP on a LocalNet with ROVS VPC CNI](e2e-localnet-vvm-ping.md).

## Step 1: Create a security group for the uplink interface

Create the group, one inbound rule for TCP 443 and one outbound rule for everything. The gateway passes it in `spec.uplink.securityGroupIDs`, so it lands on the uplink interface only: one group, one interface, one MAC address. In this topology the VM has no interface in the VPC, so the gateway's MAC address is the only one the VPC sees.

```bash
ibmcloud is security-group-create e2e-t3-gw-sg <vpc-id> --resource-group-id <resource-group-id>
ibmcloud is security-group-rule-add e2e-t3-gw-sg inbound tcp --port-min 443 --port-max 443 --remote 0.0.0.0/0
ibmcloud is security-group-rule-add e2e-t3-gw-sg outbound all --remote 0.0.0.0/0
```

The first command prints the group ID. Keep it as `<sg-id>`.

## Step 2: Create the namespace and both networks

The Layer2 CUDN needs no annotations. The LocalNet CUDN needs the four required annotations: `cidr`, `vlan-id`, `security-group-ids` and `acl-id`. The operator turns it into the VPC subnet `10.51.51.0/24`, the VLAN attachment and the NNCP.

```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: e2e-t3
---
apiVersion: k8s.ovn.org/v1
kind: ClusterUserDefinedNetwork
metadata:
  name: e2e-t3-l2
spec:
  namespaceSelector:
    matchExpressions:
      - key: kubernetes.io/metadata.name
        operator: In
        values: [e2e-t3]
  network:
    topology: Layer2
    layer2:
      role: Secondary
      ipam:
        mode: Disabled
---
apiVersion: k8s.ovn.org/v1
kind: ClusterUserDefinedNetwork
metadata:
  name: e2e-t3-localnet
  annotations:
    vpc.rovs.ibm.com/cidr: 10.51.51.0/24
    vpc.rovs.ibm.com/vlan-id: "302"
    vpc.rovs.ibm.com/security-group-ids: <sg-id>
    vpc.rovs.ibm.com/acl-id: <acl-id>
spec:
  namespaceSelector:
    matchExpressions:
      - key: kubernetes.io/metadata.name
        operator: In
        values: [e2e-t3]
  network:
    topology: Localnet
    localnet:
      role: Secondary
      ipam:
        mode: Disabled
      physicalNetworkName: e2e-t3-localnet
      vlan:
        mode: Access
        access:
          id: 302
```

Save the manifests as `e2e-t3-networks.yaml` and apply them.

```bash
oc --context <context> apply -f e2e-t3-networks.yaml
```

## Step 3: Create the VM on the Layer2 network

Create a `VPCVirtualMachine` on the Layer2 network with a static address and the gateway as its default route. Use the template of `e2e-t2-vm-a` in [Isolate two VMs on a Layer2 network with ROVS VPC CNI](e2e-t2-l2-east-west.md), with the name `e2e-t3-vm`, the marker text `e2e-t3 vm behind gateway OK`, and this `networks` block. The `gateway` field makes the router's address the VM's default route.

```yaml
spec:
  networks:
    - name: l2net
      cudnRef: e2e-t3-l2
      ipConfig:
        mode: static
        address: 10.223.0.10
        prefixLength: 24
        gateway: 10.223.0.1
```

Apply the manifest, then check that the VM has no VNI.

```bash
oc --context <context> get vni -n e2e-t3
```

The VM has no VNI, no floating IP and no security group. The list shows only the gateway's uplink VNI, which step 4 creates.

## Step 4: Create the gateway

The gateway has an uplink on the LocalNet network, with the security group and a public address range of one address. It attaches the Layer2 network at `10.223.0.1/24`. It translates the VM's outbound packets (SNAT) and sends TCP 443 on the public address to the VM (DNAT). An empty `externalAddress` in a DNAT rule matches the gateway's public address.

```yaml
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata:
  name: e2e-t3-gw
  namespace: e2e-t3
spec:
  uplink:
    network: e2e-t3-localnet
    securityGroupIDs:
      - <sg-id>
    publicAddressRange:
      enabled: true
      prefixLength: 32          # one public IP; /28 to /32 are supported
  networks:
    - name: e2e-t3-l2
      kind: ClusterUserDefinedNetwork
      address: 10.223.0.1/24
  nat:
    snat:
      - source: 10.223.0.0/24
    dnat:
      - externalPort: 443
        internalAddress: 10.223.0.10
        internalPort: 443
        protocol: tcp
```

Save it as `e2e-t3-gw.yaml`, apply it and read the status.

```bash
oc --context <context> apply -f e2e-t3-gw.yaml
oc --context <context> get vng e2e-t3-gw -n e2e-t3 -o jsonpath='{.status}'
```

The gateway was `Ready` in under a minute. The status shows the whole provisioning chain. These fields matter for step 8, because the delete uses the attachment and server IDs that the status records:

```json
{
  "phase": "Ready", "podReady": true,
  "uplinkVNIID": "<id>", "uplinkIP": "10.51.51.5",
  "uplinkMAC": "02:00:02:CC:12:EA", "uplinkAttached": true,
  "uplinkAttachmentID": "<id>", "uplinkBMServerID": "<id>",
  "publicAddressRangeID": "<id>", "publicAddressRangeCIDR": "<PAR>/32",
  "ingressRoutingTableID": "<id>"
}
```

Check that the router pod's uplink attachment holds the interface address and the public address range address. OVN port security drops inbound frames for any address that is not in the list.

```bash
oc --context <context> get pod vng-e2e-t3-gw -n e2e-t3 \
  -o jsonpath='{.metadata.annotations.k8s\.v1\.cni\.cncf\.io/networks}'
```

```text
[{"name":"e2e-t3-localnet","ips":["10.51.51.5/24","<PAR>/32"],"mac":"02:00:02:CC:12:EA"},
 {"name":"e2e-t3-l2"}]
```

When the public address is added later, the operator recreates the router pod itself because the annotation changes.

## Step 5: Test outbound traffic with ping

Open the VM console, sign in as `fedora` with the password `fedora`, and ping a public address.

```bash
virtctl console e2e-t3-vm -n e2e-t3
```

```bash
ping -c4 -W3 1.1.1.1 | tail -2
```

```text
4 packets transmitted, 4 received, 0% packet loss, time 3004ms
```

The path is the VM, the router's address `10.223.0.1`, the translation of the source address in the router, the uplink on VLAN 302, the VPC subnet, the public gateway and the internet. The ping also passed after the router pod was recreated.

## Step 6: Test inbound traffic and the security group

From a workstation on the public internet, request port 443 on the public address. Then request port 22. The security group allows only 443 in.

```bash
curl --connect-timeout 10 http://<PAR>:443/
curl -s --connect-timeout 8 http://<PAR>:22/ ; echo rc=$?
```

```text
e2e-t3 vm behind gateway OK
rc=28
```

The first request returns the marker page. The second ends with `rc=28`, a timeout, because the fabric drops it at the security group.

The inbound path is: internet, public address range, the VPC ingress routing table (next hop `10.51.51.5`), the uplink interface, OVN port security, which admits the public address, the router's `nft` DNAT from TCP 443 to `10.223.0.10:443`, the Layer2 network and the VM. The uplink VNI runs with infrastructure NAT off in the operator's design, so the packet arrives with the public address as its destination. The recorded run used an operator build from before that setting. Its uplink VNI was created with infrastructure NAT on, the VPC API default, and inbound traffic through the public address range still passed. That run was not repeated with NAT off. The return packet leaves the uplink with the public address as its source, because conntrack reverses the DNAT. Port security allows that address too.

## Step 7: Limit the private segment with a MultiNetworkPolicy

Allow only TCP 443 onto the Layer2 network. DNAT keeps the original client source address, so `0.0.0.0/0` is the right `from`.

```yaml
apiVersion: k8s.cni.cncf.io/v1beta1
kind: MultiNetworkPolicy
metadata:
  name: e2e-t3-allow-443-only
  namespace: e2e-t3
  annotations:
    k8s.v1.cni.cncf.io/policy-for: e2e-t3/e2e-t3-l2
spec:
  podSelector: {}
  policyTypes: [Ingress]
  ingress:
    - from:
        - ipBlock:
            cidr: 0.0.0.0/0
      ports:
        - protocol: TCP
          port: 443
```

Save it as `e2e-t3-mnp.yaml`, apply it, and run both checks at the same time.

```bash
oc --context <context> apply -f e2e-t3-mnp.yaml
oc --context <context> exec vng-e2e-t3-gw -n e2e-t3 -- ping -c2 -W2 10.223.0.10 | grep loss
curl -s http://<PAR>:443/
```

```text
2 packets transmitted, 0 received, 100% packet loss
e2e-t3 vm behind gateway OK
```

The ping from the router pod is blocked, and the public port 443 path keeps serving.

## Step 8: Delete the gateway

Deleting the gateway must remove everything it created. The operator deletes the VLAN attachment by the ID and the server it recorded in the status, never by a name scan that could reach another gateway's attachment.

```bash
oc --context <context> delete vng e2e-t3-gw -n e2e-t3
```

The operator log shows the order: it deletes the ingress routing table, the public address range, the uplink VLAN attachment (by ID and server), then the uplink VNI. The log lines look like this:

```text
Deleting ingress routing table
Deleting PAR                      <id>
Deleting uplink VLAN attachment   <id>  (bmServer <id>)
Deleting uplink VNI               <id>
```

After the delete, no gateway VNI and no public address range is left in the VPC. Check the interfaces with `ibmcloud is virtual-network-interfaces`, and list the public address ranges of the VPC with the `ibmcloud is` CLI.

## Next steps

Delete the remaining resources.

```bash
oc --context <context> delete multi-networkpolicy e2e-t3-allow-443-only -n e2e-t3
oc --context <context> delete vpcvirtualmachine e2e-t3-vm -n e2e-t3
oc --context <context> delete clusteruserdefinednetwork e2e-t3-l2 e2e-t3-localnet
oc --context <context> delete namespace e2e-t3
ibmcloud is security-group-delete e2e-t3-gw-sg -f
ibmcloud is vpc-address-prefix-delete <prefix-id> --vpc <vpc-id> -f
```

`<prefix-id>` is the ID of the address prefix that you created before step 1.

- [Delete a VM and its VPC resources with ROVS VPC CNI](e2e-teardown.md) explains the delete order and its failure cases.

## Where these come from

- IBM Cloud, public address ranges: [https://cloud.ibm.com/docs/vpc?topic=vpc-about-networking-for-vpc](https://cloud.ibm.com/docs/vpc?topic=vpc-about-networking-for-vpc)
- IBM Cloud, ingress routing: [https://cloud.ibm.com/docs/vpc?topic=vpc-about-custom-routes](https://cloud.ibm.com/docs/vpc?topic=vpc-about-custom-routes)
