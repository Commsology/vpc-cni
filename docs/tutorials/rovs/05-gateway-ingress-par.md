# Route inbound traffic to a ROVS VM with a PAR


Give a VPCNetworkGateway a public address range (PAR), a scoped security group and a firewall, so that internet traffic reaches a Layer2 VM through the gateway.

Time: 30 minutes. By the end of this tutorial you will have:

- a security group scoped to the gateway's uplink VNI;
- a gateway with a PAR, an ingress routing table that delivers the PAR to the uplink VNI, a DNAT rule for port 443 and a firewall;
- a check that the PAR is bound into OVN port security on the uplink attachment;
- a ping from the internet to an address in the PAR, answered through the gateway;
- a delete that releases the PAR, because a PAR is billable.

![Diagram: A request from the internet reaches the public address range, the ingress routing table delivers it to the uplink VNI, which has a security group, and the gateway router pod applies the firewall and forwards port 443 to the Layer2 VM.](../../images/05-gateway-ingress-par.drawio.svg)

The diagram shows the inbound path. Callout 1 is the PAR (step 1). Callout 2 is the ingress routing table that the operator creates with it (step 2). Callout 3 is the security group on the uplink VNI (step 1). Callout 4 is the uplink VNI with infrastructure NAT off (step 1). Callout 5 is the gateway router pod with the firewall and the DNAT rule (steps 1 and 3). Grey labels were built in tutorial 02; bold labels are created here. [Download the editable diagram](../../images/05-gateway-ingress-par.drawio.svg).

## Why a PAR needs infrastructure NAT off

A floating IP is 1:1 NAT: the VPC fabric rewrites the destination to the VNI's private address before it delivers the packet. A PAR is routed: the packet must arrive with its public destination address unchanged. Infrastructure NAT, a setting on the VNI, rewrites the destination, so it stops a routed PAR address arriving intact. The operator creates the uplink VNI with infrastructure NAT off, so both a floating IP and a PAR work. The VPC API accepts IP spoofing only when infrastructure NAT is on, so the operator also creates the VNI with spoofing off.

Two consequences follow.

- With infrastructure NAT off, the fabric no longer translates the uplink's private address on the way out. The gateway's SNAT therefore translates to the floating IP first, then to the PAR base address, and masquerades only while neither exists. Masquerading to the private address would drop all egress.
- Changing `enable_infrastructure_nat` on a VNI that is already attached breaks the uplink in both directions. A VNI that was created with the setting off attaches and works. To change the setting, recreate the gateway; do not change the live VNI.

## Before you begin

- The stack from [Route a ROVS Layer2 VM to the internet through a gateway](02-l2-gateway-egress.md) exists: the Layer2 and LocalNet CUDNs, the gateway and the VM. IAM grant (c) from [Prepare a ROVS cluster for the VPC CNI operator](00-prerequisites.md) is in place.
- The account is allowed to allocate a PAR. A PAR allocates a public CIDR and is billable. Check:

  ```bash
  ibmcloud is public-address-ranges 2>&1 | head
  ```

The commands use these placeholders. Replace each one once.

- `$CTX` is your `oc` context for the cluster.
- `<VPC_ID>` is the ID of the VPC.
- `<SG_ID>` is the ID of the security group from step 1.
- `<PAR_CIDR>` and `<PAR_IP>` are the CIDR the PAR was allocated, and one usable address in it.

## Terms used in this tutorial

- **Public address range (PAR):** a public CIDR that the VPC allocates and routes to a target that you choose. Prefix lengths 28 to 32 are allowed; a `/29` is 8 addresses.
- **Ingress routing table:** a VPC routing table that applies to traffic entering the VPC from the internet. It holds the route that delivers the PAR to the uplink VNI.
- **Uplink VNI:** the virtual network interface that connects the gateway to the VPC subnet of its LocalNet CUDN.
- **Infrastructure NAT:** a VNI setting that makes the VPC fabric translate between the VNI's private address and a public one.
- **OVN port security:** the OVN rule that lets a port send and receive only the addresses it was given. The PAR must be among the addresses on the uplink attachment.
- **Security group:** the VPC's stateful firewall at the network interface.
- **DNAT:** destination NAT. The gateway rewrites the destination of an inbound packet to the VM's address and port.
- **`VPCNetworkGateway` (`vng`):** the custom resource that builds the gateway.

## Step 1: Create a security group and the gateway with a PAR

A dedicated security group is attached to exactly one VNI, never the VPC default group. The command creates the group, allows inbound TCP 443 from anywhere and all outbound traffic. The group is stateful, so replies pass without extra rules.

```bash
SG=$(ibmcloud is security-group-create nrt-t7-uplink-sg <VPC_ID> --output json | \
     python3 -c "import sys,json;print(json.load(sys.stdin)['id'])")
ibmcloud is security-group-rule-add $SG inbound tcp --port-min 443 --port-max 443 --remote 0.0.0.0/0
ibmcloud is security-group-rule-add $SG outbound all --remote 0.0.0.0/0
echo $SG
```

The last command prints the group's ID, which is `<SG_ID>`.

The security group is set when the VNI is created, so recreate the gateway with `uplink.securityGroupIDs`. `publicAddressRange.prefixLength` is the size of the PAR. The `dnat` rule forwards inbound TCP 443 to the VM. The firewall allows inbound 443 and denies inbound 22. With a PAR, `floatingIP.enabled` is not needed: the PAR provides the public addressing.

```yaml
spec:
  uplink:
    network: nrt-phase3-vlan311
    namespace: nrt-phase3
    securityGroupIDs: ["<SG_ID>"]
    publicAddressRange:
      enabled: true
      prefixLength: 29
  networks:
    - name: nrt-phase3-l2
      kind: ClusterUserDefinedNetwork
      address: 10.99.0.1/24
  nat:
    snat:
      - source: 10.99.0.0/24
        priority: 100
    dnat:
      - externalPort: 443
        internalAddress: 10.99.0.10
        internalPort: 443
        protocol: tcp
        priority: 100
  firewall:
    enabled: true
    rules:
      - name: allow-https-in
        action: allow
        direction: ingress
        protocol: tcp
        port: 443
      - name: deny-ssh-in
        action: deny
        direction: ingress
        protocol: tcp
        port: 22
```

The firewall chain drops every packet that no rule accepts, and it always accepts replies to established connections. A rule list with only `ingress` rules would therefore drop new outbound connections from the segments. The operator adds a default accept for outbound traffic on the uplink when the list has no `egress` rule. Writing any `direction: egress` rule of your own removes that default, so a rule such as the next one limits outbound traffic to DNS:

```yaml
      - name: only-dns-out
        action: allow
        direction: egress
        protocol: udp
        port: 53
```

Egress from the L2 VM left through the gateway's floating IP once SNAT stopped masquerading.
<!-- ev: sg-and-egress -->

## Step 2: Confirm the PAR and the ingress routing table

The operator records the PAR and its routing table in the gateway status.

```bash
oc --context "$CTX" -n nrt-phase3 get vng nrt-phase3-gw -o jsonpath='
par={.status.publicAddressRangeCIDR}
parID={.status.publicAddressRangeID}
rt={.status.ingressRoutingTableID}
attached={.status.uplinkAttached}{"\n"}'

ibmcloud is public-address-ranges | grep <gateway name>
```

The status shows a CIDR, a PAR ID, an ingress routing table ID and `attached=true`. In the VPC, the PAR was bound to the VPC and the zone, and its ingress routing table had `route_internet_ingress: true` and a deliver route from the PAR to the uplink VNI's private address.
<!-- ev: par-created -->

## Step 3: Confirm the PAR is in OVN port security

OVN drops packets to an address that the port was not given. Read the router pod's network annotation.

```bash
oc --context "$CTX" -n nrt-phase3 get pod vng-nrt-phase3-gw \
  -o jsonpath='{.metadata.annotations.k8s\.v1\.cni\.cncf\.io/networks}{"\n"}'
```

The `ips` list of the uplink entry holds the uplink's private address and the PAR CIDR, for example `["172.22.194.6/26","198.51.100.104/29"]`. If the PAR is missing, inbound packets are dropped before they reach the pod, and `tcpdump` on the router shows nothing.
<!-- ev: par-port-security -->

## Step 4: Serve a marker page from the VM

The VM serves a one-line page on port 443, the port that the DNAT rule and the security group allow. Reach the guest as in [Route a ROVS Layer2 VM to the internet through a gateway](02-l2-gateway-egress.md), step 4.

```bash
sudo dnf install -y python3
echo "nrt-t7 marker" | sudo tee /var/www-index.html
sudo python3 -m http.server 443 --directory /var --bind 0.0.0.0 &>/var/log/t7-http.log &
```

The web server starts in the background. From the gateway, `curl 10.99.0.10:443` returns the marker text, which shows that the segment side works.

## Step 5: Test the inbound path

Set `PAR_IP` to an address in the PAR, and send requests from the public internet.

```bash
PAR_IP=<PAR_IP>

# inbound 443
curl -sS --max-time 20 http://$PAR_IP:443/www-index.html

# a port that the security group does not allow
curl -sS --max-time 10 http://$PAR_IP:8080/ ; echo "rc=$?"

# port 22, denied by the gateway firewall although nothing DNATs it
ssh -o ConnectTimeout=10 fedora@$PAR_IP ; echo "rc=$?"
```

Check each result. The first request reaches the VM through the DNAT rule. The second times out when the security group blocks the port. The third is refused or times out when the firewall denies it. A ping to the PAR from the internet was answered 4 out of 4 times at about 36 ms. A TCP connection to port 443 was reset after 37 ms, which shows the DNAT rule was reached when nothing listened. The router's raw prerouting counter counted 8 packets for the PAR. These figures come from one test run. Its counter showed a `/28` destination and the ping went to the address ending in `.192`, so the run used a different range from the `/29` in the YAML in step 1. Check your own range with the `ips` list in step 3.
<!-- ev: par-inbound -->

Inside the guest, `ping -c4 1.1.1.1` shows that egress still works.

## Step 6: Delete the gateway and check that the PAR is released

Deleting the gateway removes the PAR, its ingress routing table and the uplink VNI. A PAR that is left behind is billable.

```bash
oc --context "$CTX" -n nrt-phase3 delete vng nrt-phase3-gw --wait=true
ibmcloud is public-address-ranges | grep <name> || echo "PAR released"
ibmcloud is security-group-delete $SG -f
```

The output shows `PAR released`, and the security group is deleted. No PAR of the gateway remained after the delete.
<!-- ev: par-release -->

## If it fails

- **Inbound packets never arrive and `tcpdump` on the router shows nothing.** Check in this order: the uplink VNI's infrastructure NAT setting (it must be off), the `ips` annotation of step 3, and the ingress routing table of step 2.
- **Enabling `spec.firewall` drops all traffic.** The operator's firewall chain must match the uplink interface name `net1`. Use an operator version that does.
- **Outbound connections from the segment fail with an ingress-only firewall.** Use an operator version that adds the default outbound accept, or write an `egress` rule.
- **Egress fails after infrastructure NAT was turned off.** The SNAT rule must translate to the floating IP or the PAR base address. Use an operator version that does, and recreate the gateway.

## Next steps

Step 6 removed the PAR and the gateway. The VM and the CUDNs from tutorial 02 remain. To remove them, follow [Delete ROVS VPC CNI resources in the right order](08-teardown.md).

- [Expose a ROVS VM with a floating IP and a security group](06-vm-ingress-policy.md) brings inbound traffic straight to a LocalNet VM, with no gateway.

## Where these come from

- Data-path design of the gateway: [Trace VM traffic through the VPC CNI data path](../../reference/data-path.md)
- Annotation schemas: [Look up VPC CNI annotations for LocalNet networks](../../reference/annotations-reference.md)
