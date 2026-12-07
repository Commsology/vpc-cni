# Give a ROVS VM its own public address with one-to-one NAT

Map one public address from a gateway's public address range to a VM on a ROVS Layer 2 network, so the VM receives and sends traffic on its own address.

By the end of this tutorial you will have:

- a gateway with a public address range of eight addresses;
- one address of that range mapped to one VM, so everything sent to that address reaches the VM on every port and everything the VM sends leaves from that address;
- a gateway firewall that opens only the ports you choose;
- the rules the operator checks, and the commands and console page that change a mapping.

A VM on a gateway network normally shares the gateway's floating IP. This is port address translation (PAT): many VMs use one address and the gateway rewrites the ports. One-to-one NAT replaces that for the VMs you map.

![Diagram: The internet connects to a public address range, which connects to a VPCNetworkGateway. The gateway reaches Layer 2 network my-l2, 10.99.0.0/24, which holds the VM 10.99.0.20 that has its own public address and other VMs that share the gateway address. An uplink security group and a gateway firewall filter the traffic.](../../images/09-one-to-one-nat.drawio.svg)

[Download the diagram](../../images/09-one-to-one-nat.drawio.svg) to open and edit it in draw.io. Bold labels are created in this tutorial and grey labels are VMs that have no mapping.

1. A public address range with one address mapped to the VM.
2. A security group on the uplink with inbound rules for the public addresses.
3. The gateway with the one-to-one mapping.
4. The gateway firewall, which opens only the ports you allow.
5. The VM that gets its own public address.

## Before you begin

- A gateway with a Layer 2 network and a VM on it exists. [Route a ROVS Layer2 VM to the internet through a gateway](02-l2-gateway-egress.md) builds this.
- [Route inbound traffic to a ROVS VM with a PAR](05-gateway-ingress-par.md) explains the public address range, the uplink security group and the firewall that this page relies on.
- `kubectl` is signed in to the cluster.

The steps use these placeholders and example values.

- `my-ns` is the namespace of the gateway and `my-uplink` is its uplink network. `my-l2` is the Layer 2 network. Replace them with your names.
- `<name>` is the name of the gateway.
- `<SG_ID>` is the ID of the security group on the uplink VNI.
- `163.1.2.10` is an example public address from the range, and `10.99.0.20` is the address of the VM. Use your own.

## Terms used in this tutorial

- **One-to-one NAT:** network address translation that maps one public address to one internal address. The field is `spec.nat.oneToOne`.
- **PAT:** port address translation. Many VMs share one public address and the gateway rewrites source ports to tell the connections apart.
- **PAR:** public address range, a block of public IPv4 addresses that the VPC routes to the gateway. `prefixLength: 29` gives 8 addresses.
- **Base address:** the first address of the range. It is the shared address for every VM without a mapping, so it cannot be mapped.
- **Uplink:** the gateway's connection to the VPC. It is a VNI (virtual network interface) on the LocalNet network that `uplink.network` names.
- **Uplink security group:** the VPC security group on the uplink VNI. It filters inbound traffic to the public addresses.
- **Connection tracking:** the gateway's record of open connections. On a high availability (HA) gateway the standby member holds a copy.
- **BFF:** the console's backend service. It sends your changes to the cluster with your identity.

## Step 1: Add a public address range to the gateway

Set the uplink of the gateway so that it has a public address range. The uplink security group holds the inbound rules for the public addresses. `publicAddressRange` with `prefixLength: 29` asks for 8 addresses.

```yaml
spec:
  uplink:
    network: my-uplink
    namespace: my-ns
    securityGroupIDs: ["<SG_ID>"]
    publicAddressRange: {enabled: true, prefixLength: 29}
  networks:
    - {name: my-l2, kind: ClusterUserDefinedNetwork, address: 10.99.0.1/24}
  nat:
    snat: [{source: 10.99.0.0/24, priority: 100}]
```

The `snat` rule gives every VM on `my-l2` that has no mapping the shared address. Apply the gateway with `kubectl -n my-ns apply -f <file>`.

## Step 2: Read the range

Read the CIDR of the range from the gateway status.

```bash
kubectl -n my-ns get vng <name> -o jsonpath='{.status.publicAddressRangeCIDR}'
```

The output is the range as a CIDR. Pick an address inside it that is not the first one. The first address is the base address.

## Step 3: Map an address to the VM and open the ports

Add the mapping and a firewall to the gateway. A gateway with no firewall rules forwards everything, so a mapping would put every port of the VM on the internet, limited only by the uplink security group. The firewall rule here allows TCP port 443 and nothing else.

```yaml
spec:
  nat:
    snat: [{source: 10.99.0.0/24, priority: 100}]
    oneToOne:
      - externalAddress: 163.1.2.10
        internalAddress: 10.99.0.20
  firewall:
    enabled: true
    rules:
      - {name: https, direction: ingress, action: allow, protocol: tcp, port: 443}
```

`externalAddress` is the public address and `internalAddress` is the VM. Apply it as in step 1.

The operator checks these rules. A failed check stops the gateway change and the status says why. Nothing is skipped silently.

- The gateway has a public address range, and `externalAddress` is inside it.
- `externalAddress` is not the base address of the range.
- `internalAddress` is inside one of the gateway's networks and is not the gateway's own address there.
- No address is used twice.

## Step 4: Check the mapping

Read the gateway and its events to see the status and any refusal.

```bash
kubectl -n my-ns describe vng <name>
```

The status names the reason when the operator refuses a mapping. The operator raises a `Warning OneToOneOpen` event when it finds a gateway with no firewall rules, and it adds no rules itself.

Then connect to the public address from a host on the internet. In one run the mapped address answered a ping about a minute after the change.
<!-- ev: ping -->

## Step 5: Change a mapping in the console

You can also work in the console. Open the gateway, then the **Uplink** tab. The **One-to-one NAT** card shows the range, lists the mappings, and adds or removes one. Each change asks you to confirm. The prompt says whether the pods are rebuilt one at a time (HA gateway) or the single pod is recreated. The card warns when the gateway has no firewall rules, and shows the operator's message if it refused a mapping.

The BFF call behind the card is `PUT /api/v1/network-gateways/{name}/one-to-one?namespace=…` with `{"mappings":[{"externalAddress":"…","internalAddress":"…"}]}`. It needs a write role, and an empty list removes all mappings. In one check of the endpoint, it refused bad input with HTTP status 400, set and removed the mapping, left the other NAT rules alone, and the mapped address answered a ping about a minute after the change.
<!-- ev: bff -->

## What changing a mapping does

The cluster network lets through only the addresses that are bound to the uplink, and a range counts as its first address alone. So each mapped public address is bound to the uplink on its own. Adding or removing a mapping therefore changes the gateway pod, and so does changing which VM an address goes to.

An HA gateway is rebuilt one member at a time, with no outage. A single-pod gateway is recreated, which cuts its traffic for a short time.

Both HA members get the same rules. After a failover the public range routes point at the new active member, and connection tracking is already copied to the standby.

## What the third address of a range showed

- The third address of a /29 worked in both directions. One security group rule per port covers the whole range, so no rule per address is needed.
- The operator refused the base address of the range. The last address of the range was not mapped.
- VMs behind the gateway cannot use the VPC name servers when their traffic leaves from a public address. Give such VMs a public resolver such as `1.1.1.1`.
<!-- ev: live-results -->

## Where these come from

- `test/e2e/rovs/onetoone.sh`: the live test of the mapping, the ports and the third address of a /29.
- `api/v1alpha1/vpcnetworkgateway_types.go`: the `oneToOne` field and its rules.
- IBM Cloud, [About networking for VPC](https://cloud.ibm.com/docs/vpc?topic=vpc-about-networking-for-vpc): public address ranges and floating IPs.

## Next steps

To remove a mapping, set `oneToOne` to an empty list or remove it, and apply the gateway again. Then follow [Delete ROVS VPC CNI resources in the right order](08-teardown.md) when you no longer need the scenario.
