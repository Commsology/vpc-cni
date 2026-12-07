# Expose a ROVS VM with a floating IP and a security group


Attach a floating IP and a dedicated security group to the VNI of a LocalNet VM, so that the internet reaches port 443 on the VM and no other port.

Time: 30 minutes. By the end of this tutorial you will have:

- a security group attached to exactly one VNI, the VNI of the VM;
- a VM with a floating IP that serves a marker page on port 443 to the internet;
- a check that a port the group does not allow times out, including port 22 while the guest listens on it;
- a delete that releases the floating IP.

This tutorial does not use a gateway: the traffic goes to the VM's own VNI.

![Diagram: A request from the internet reaches the floating IP, which the VPC fabric NATs to the VM's VNI. A security group on that VNI allows port 443 only. The VM serves a marker page on port 443.](../../images/06-vm-ingress-policy.drawio.svg)

The diagram shows the path. Callout 1 is the floating IP (step 1). Callout 2 is the VM's VNI with infrastructure NAT on (step 1). Callout 3 is the security group on that VNI (step 1). Callout 4 is the VM and its marker page (step 2). All four are created here. [Download the editable diagram](../../images/06-vm-ingress-policy.drawio.svg).

## Why VM ingress is simpler than gateway ingress

The operator creates a VM's VNI with infrastructure NAT on. A floating IP is 1:1 NAT, so the VPC fabric translates the public address to the VM's private address in the ordinary way. What this tutorial checks is that a security group works on a VNI that is attached through the containers API, and that it blocks at the VPC fabric and not in the guest.

## Before you begin

- The stack from [Give a ROVS LocalNet VM internet egress with VPC CNI](01-localnet-vm-egress.md) exists: the LocalNet CUDN and the VM. The next step replaces the VM.
- You have `<VPC_ID>`, the ID of the VPC, and `$CTX`, your `oc` context.

## Terms used in this tutorial

- **Floating IP:** a public address that the VPC maps 1:1 to a private address.
- **VNI:** virtual network interface, the VPC object that holds a MAC address and a reserved IP address.
- **Infrastructure NAT:** a VNI setting that makes the VPC fabric translate between the VNI's private address and a public one.
- **Security group:** the VPC's stateful firewall at the network interface. It allows only what its rules list.
- **`VPCVirtualMachine` (`vvm`):** the custom resource that creates a VM together with its VNIs.
- **Marker page:** a one-line page that the VM serves, so that a request has a visible answer.
- **QEMU guest agent:** a service in the guest that lets the host run read-only commands without a network connection.

## Step 1: Create a security group and a VM that uses it

One group is attached to one VNI, one MAC address, and never the VPC default group. The commands create the group, allow inbound TCP 443 from anywhere and all outbound traffic.

```bash
SG=$(ibmcloud is security-group-create nrt-t9-vm-sg <VPC_ID> --output json | \
     python3 -c "import sys,json;print(json.load(sys.stdin)['id'])")
ibmcloud is security-group-rule-add $SG inbound tcp --port-min 443 --port-max 443 --remote 0.0.0.0/0
ibmcloud is security-group-rule-add $SG outbound all --remote 0.0.0.0/0
```

Recreate the VM with a floating IP and the group. Replace `<SG_ID>` with the value of `$SG`.

```yaml
spec:
  networks:
    - name: vpcnet
      cudnRef: nrt-phase2-vlan310
      floatingIP: true
      securityGroups: ["<SG_ID>"]
```

Read the VM's addresses and the targets of the group.

```bash
oc --context "$CTX" -n nrt-phase2 get vvm nrt-phase2-vm \
  -o jsonpath='ip={.status.networks[0].ip} fip={.status.networks[0].fipAddress}{"\n"}'
ibmcloud is security-group $SG --output json | \
  python3 -c "import sys,json;print('targets:',[t.get('name') for t in json.load(sys.stdin).get('targets',[])])"
```

The status shows the VM's private address and its floating IP. The group has exactly one target, `nrt-phase2-vm-vpcnet`, a `virtual_network_interface`.
<!-- ev: sg-one-target -->

## Step 2: Serve a marker page on port 443

The VM serves a one-line page on port 443, so that the request in step 3 has an answer. Run the commands in the guest. The group blocks port 22 from everywhere, including from inside the cluster, so `virtctl ssh` does not connect. Use the QEMU guest agent for read-only checks, or add a temporary rule for port 22. `ss -tln` works through the agent; sockets and `ping` do not. See [Prepare a ROVS cluster for the VPC CNI operator](00-prerequisites.md).

```bash
echo "nrt-t9 marker" | sudo tee /var/index.html
sudo python3 -m http.server 443 --directory /var --bind 0.0.0.0 &>/var/log/t9-http.log &
sudo ss -tlnp | grep 443
```

The `ss` output shows a listener on port 443.

## Step 3: Test the inbound path and the security group

Set `FIP` to the floating IP from step 1, and send requests from the public internet.

```bash
FIP=<FIP>

curl -sS --max-time 20 http://$FIP:443/index.html
curl -sS --max-time 10 http://$FIP:8080/ ; echo rc=$?
ssh -o ConnectTimeout=10 fedora@$FIP ; echo rc=$?
```

The first request returns `nrt-t9 marker`. The second times out, because the group does not allow port 8080; it timed out after 12 seconds. The third times out while the guest listens on port 22 as well as 443. Both ports showed `LISTEN 0.0.0.0` in the guest, so the drop happens at the VPC fabric and not in a guest firewall.
<!-- ev: inbound-and-sg -->

## Step 4: Delete the VM and check that the floating IP is released

Deleting the `vvm` removes its VNI and the floating IP with it. A floating IP that is left behind is billable.

```bash
oc --context "$CTX" -n nrt-phase2 delete vvm nrt-phase2-vm --wait=true
ibmcloud is floating-ips | grep $FIP || echo "FIP released"
ibmcloud is security-group-delete $SG -f
```

The output shows `FIP released`, and the group is deleted.
<!-- ev: fip-released -->

## If it fails

- **`virtctl ssh` stops working after the group is attached.** The group blocks port 22 everywhere. Use the guest agent, or add a temporary inbound rule for port 22 and remove it afterwards.

## Next steps

Step 4 removed the VM, the floating IP and the group. To remove the rest of the stack, follow [Delete ROVS VPC CNI resources in the right order](08-teardown.md).

- [Build ROVS topology variants with the VPC CNI operator](07-topology-variants.md) runs five smaller variants of the topologies in tutorials 01 and 02.

## Where these come from

- Annotation schemas: [Look up VPC CNI annotations for LocalNet networks](../../reference/annotations-reference.md)
- Data-path design: [Trace VM traffic through the VPC CNI data path](../../reference/data-path.md)
