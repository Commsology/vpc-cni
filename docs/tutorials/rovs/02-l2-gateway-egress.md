# Route a ROVS Layer2 VM to the internet through a gateway

Put a VM on a ROVS Layer2 network with no VPC address, and give it internet access through a VPCNetworkGateway whose uplink sits on a LocalNet network.

By the end of this tutorial you will have:

- a LocalNet CUDN for the gateway's uplink and a Layer2 CUDN for the VM, in one namespace;
- a `VPCNetworkGateway` with an uplink VNI, a floating IP, a router pod and a source NAT rule;
- an uplink that you proved from inside the router pod;
- a VM at `10.99.0.10` on the Layer2 network, with the gateway as its default route;
- a ping from the VM to `google.com` that goes through the gateway.

![Diagram: A Layer2 network 10.99.0.0/24 holds the VM at 10.99.0.10. The router pod of the gateway holds 10.99.0.1 on it. The pod's uplink is attached to the VLAN 311 subnet 172.22.194.0/26 through a VNI at 172.22.194.5, and a floating IP on that VNI connects it to the internet.](../../images/02-l2-gateway-egress.drawio.svg)

[Download the editable diagram](../../images/02-l2-gateway-egress.drawio.svg). Grey labels exist before this tutorial. Bold labels are created here.

1. The two CUDNs: the LocalNet uplink network on VLAN 311 and the Layer2 network (step 1).
2. The `VPCNetworkGateway`, with its uplink VNI at 172.22.194.5 and its router pod (steps 2 and 3).
3. The floating IP on the uplink VNI (steps 2 and 4).
4. The VM on the Layer2 network at 10.99.0.10 (step 5).

## Before you begin

- You finished [Prepare a ROVS cluster for the VPC CNI operator](./00-prerequisites.md), including IAM grant c. The uplink VNI sets `enable_infrastructure_nat=false`, which needs the permission `manage-infrastructure-nat`. Without it the gateway fails when it creates the VNI.
- The operator build attaches the uplink VNI to the worker. An operator build that does not attach it creates the VNI and leaves the gateway with no data path.
- You finished [Give a ROVS LocalNet VM internet egress with VPC CNI](./01-localnet-vm-egress.md), or you know its Terms. This page reuses its Fedora VM template.
- The variable `CTX` holds your kube context.
- You have an SSH key pair, and you know your public IP address as seen from the internet.

The steps use these placeholders. Replace each one once and keep the value.

- `<DEFAULT_SG_ID>`, `<DEFAULT_ACL_ID>` and `<PGW_ID>` are the IDs of the security group, the network ACL and the public gateway, as in tutorial 01.
- `<CLUSTER_ID>` is the ID of the cluster.
- `<SG_ID>` is the ID of the security group of the uplink VNI. In step 1 it is `<DEFAULT_SG_ID>`.
- `<RULE_ID>` is the ID of the temporary rule that step 6 adds.
- `<KEY>` is the path to your SSH private key.

## Terms used in this tutorial

- **Layer2 CUDN:** a network that exists only inside OVN, with no VPC subnet and no VPC addresses. VMs on it reach other networks through a router.
- **LocalNet CUDN:** a network on a VLAN of the platform physnet `vpc-vlans`. The operator creates a VPC subnet for it.
- **`VPCNetworkGateway`:** this operator's gateway object. It creates an uplink VNI, a floating IP and a router pod that connects networks and translates addresses.
- **Uplink:** the gateway's connection to the VPC. It is a VNI on a LocalNet network.
- **VNI:** virtual network interface. A VPC resource that holds a MAC address and a reserved IP address.
- **Infrastructure NAT:** a VNI setting. When it is on, the VPC translates between the private address and a floating IP. The uplink VNI turns it off, so return traffic for translated flows arrives untranslated.
- **Floating IP:** a public IP address that the VPC maps to a VNI.
- **Router pod:** the pod of the gateway. It has one interface on the uplink (`net1`) and one on each network that it routes (`net2` here), and it runs the NAT rules.
- **Source NAT (SNAT):** a rule that replaces the source address of outbound packets. Here it replaces `10.99.0.0/24` with the floating IP.
- **Destination NAT (DNAT):** a rule that sends traffic that arrives at an external port to an internal address and port.
- **Pinned attachment:** an attachment of the uplink VNI to the worker that runs the router pod, not to any worker.
- **Security group:** the VPC firewall of an interface. It is stateful.
- **`virtctl`:** the KubeVirt command line client.
- **QEMU guest agent:** a program in the guest that the host can ask to run commands.

## Step 1: Create the two CUDNs

The LocalNet CUDN faces the VPC. The gateway's uplink VNI lives in its subnet. The Layer2 CUDN is the tenant segment. It has no VPC presence and reaches the world only through the gateway. The annotations of the LocalNet CUDN are explained in step 2 of tutorial 01. Save this as `cudns.yaml`.

```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: demo-gw
---
apiVersion: k8s.ovn.org/v1
kind: ClusterUserDefinedNetwork
metadata:
  name: demo-gw-vlan311
  annotations:
    vpc.rovs.ibm.com/cidr: "172.22.194.0/26"
    vpc.rovs.ibm.com/vlan-id: "311"
    vpc.rovs.ibm.com/security-group-ids: "<DEFAULT_SG_ID>"
    vpc.rovs.ibm.com/acl-id: "<DEFAULT_ACL_ID>"
    vpc.rovs.ibm.com/public-gateway-id: "<PGW_ID>"
spec:
  namespaceSelector:
    matchExpressions:
      - key: kubernetes.io/metadata.name
        operator: In
        values: ["demo-gw"]
  network:
    topology: Localnet
    localnet:
      role: Secondary
      physicalNetworkName: vpc-vlans
      ipam: { mode: Disabled }
      vlan:
        mode: Access
        access: { id: 311 }
---
apiVersion: k8s.ovn.org/v1
kind: ClusterUserDefinedNetwork
metadata:
  name: demo-gw-l2
spec:
  namespaceSelector:
    matchExpressions:
      - key: kubernetes.io/metadata.name
        operator: In
        values: ["demo-gw"]
  network:
    topology: Layer2
    layer2:
      role: Secondary
      ipam: { mode: Disabled }
```

```bash
oc --context "$CTX" apply -f cudns.yaml
```

Check that the LocalNet CUDN gets a subnet. The annotation `vpc.rovs.ibm.com/subnet-status` reads `available`, as in step 2 of tutorial 01.

## Step 2: Create the gateway

`uplink.floatingIP.enabled: true` is required here. The uplink VNI runs with `enable_infrastructure_nat=false`, so that translated return traffic and public-address-range addresses arrive untranslated. With infrastructure NAT off, the subnet's public gateway does not provide egress for that VNI. Without a floating IP the router pod reaches nothing: `curl` to `1.1.1.1` and to `161.26.0.7` both failed from the pod while its routes and NAT rules were correct.

The `nat.snat` rule translates the source `10.99.0.0/24`. A rule with no `translatedAddress` translates to the gateway's floating IP. When the gateway has no floating IP, the rule translates to the base address of its public address range. When it has neither yet, the rule falls back to `masquerade`, and egress from the private uplink address times out. The rule in this tutorial names no address, so it uses the floating IP.

The `networks` list names each network that the router joins. `address: 10.99.0.1/24` is the router's address on the Layer2 network, and it is the default gateway of the VMs. Save this as `gateway.yaml`.

```yaml
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCNetworkGateway
metadata:
  name: demo-gw
  namespace: demo-gw
spec:
  uplink:
    network: demo-gw-vlan311
    namespace: demo-gw
    floatingIP:
      enabled: true
  networks:
    - name: demo-gw-l2
      kind: ClusterUserDefinedNetwork
      address: 10.99.0.1/24
  nat:
    snat:
      - source: 10.99.0.0/24
        priority: 100
```

```bash
oc --context "$CTX" apply -f gateway.yaml
```

The operator creates the uplink VNI at `172.22.194.5` in the VLAN 311 subnet, a floating IP, and the router pod `vng-demo-gw`. The pod has `net1` on the uplink and `net2` with `10.99.0.1/24` on the Layer2 network.
<!-- ev: gateway-create -->

## Step 3: Check the uplink attach

Read the attach state from the gateway status.

```bash
oc --context "$CTX" -n demo-gw get vng demo-gw \
  -o jsonpath='attached={.status.uplinkAttached} worker={.status.uplinkWorkerID} ip={.status.uplinkIP} fip={.status.floatingIP}{"\n"}'
```

```text
attached=true worker=kube-…-0000032f ip=172.22.194.5 fip=149.81.218.2
```

Then read the attachment through the containers API.

```bash
ibmcloud ks vni ls --cluster-id <CLUSTER_ID> | grep 311
```

```text
02d7-5956323f-…  kube-…-0000032f  172.22.194.5  02:00:02:C9:60:33  311  no  no
```

The `Floating` column is `no`, on purpose. The attachment is pinned to the worker that runs the router pod. A floating attachment resolves to an arbitrary worker, which may not be the worker of the pod, and then the traffic never arrives. When the pod moves to another worker, the operator detaches the VNI and attaches it to the new worker.
<!-- ev: uplink-attach -->

## Step 4: Prove the uplink before you add a VM

Run `curl` inside the router pod. The service at `1.1.1.1` reports the address that it sees.

```bash
oc --context "$CTX" -n demo-gw exec vng-demo-gw -- \
  curl -sS --max-time 15 https://1.1.1.1/cdn-cgi/trace | grep '^ip='
```

```text
ip=149.81.218.2
```

The reported address is the gateway's floating IP.
<!-- ev: uplink-proof -->

## Step 5: Create a VM on the Layer2 network

A Layer2 network has no VPC subnet, so the VM gets no VNI and no assigned address. The address is static, and `prefixLength` is required. Point `gateway` at the router's address on the Layer2 network. The operator writes the VPC resolvers into the cloud-init of Layer2 guests too. That is why `ping google.com` resolves from a segment with no VPC presence.

Save this as `vm.yaml`. The `virtualMachineTemplate` is the same Fedora template as tutorial 01, step 3, with the name `demo-gw-vm`. It includes a `cloudInitNoCloud` volume. Put the network part of the VM spec in place of the elided lines, and keep the rest of the template from tutorial 01.

```yaml
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCVirtualMachine
metadata:
  name: demo-gw-vm
  namespace: demo-gw
spec:
  networks:
    - name: l2net
      cudnRef: demo-gw-l2
      ipConfig:
        mode: static
        address: "10.99.0.10"
        prefixLength: 24
        gateway: "10.99.0.1"
  virtualMachineTemplate:
    runStrategy: Always
    # dataVolumeTemplates and template: the Fedora template from tutorial 01, step 3
```

```bash
oc --context "$CTX" apply -f vm.yaml
```

Check that `oc --context "$CTX" -n demo-gw get vvm demo-gw-vm` shows the phase `Ready`.

## Step 6: Get a shell in the VM

A VM with only a Layer2 interface cannot be reached with `virtctl ssh` or `virtctl port-forward`. Both aim at an OVN overlay address that the API proxy cannot route to. The QEMU guest agent does not help either. SELinux confines it, so `guest-exec` cannot ping, open sockets or read `/tmp` files. DNS lookups do work through it, because `systemd-resolved` is a separate daemon that SELinux does not confine.

A DNAT rule on the gateway and a temporary security-group rule do work. Limit the security-group rule to your own IP address, and remove both when you are done. The commands do four things in order. They add the DNAT rule on the gateway, open port 2222 to your address on the security group of the uplink VNI, connect over SSH through the gateway's floating IP, and delete the security-group rule.

```bash
oc --context "$CTX" -n demo-gw patch vng demo-gw --type=merge -p '{
  "spec":{"nat":{"snat":[{"source":"10.99.0.0/24","priority":100}],
  "dnat":[{"externalPort":2222,"internalAddress":"10.99.0.10","internalPort":22,
           "protocol":"tcp","priority":100}]}}}'

MYIP=$(curl -s https://api.ipify.org)
ibmcloud is security-group-rule-add <SG_ID> inbound tcp \
  --port-min 2222 --port-max 2222 --remote "$MYIP"

ssh -p 2222 -i <KEY> fedora@149.81.218.2 "ping -c 4 google.com"

ibmcloud is security-group-rule-delete <SG_ID> <RULE_ID> -f
```

The SSH address `149.81.218.2` is the floating IP from step 3. Replace it with yours. The rule ID comes from the output of `security-group-rule-add`. When the SSH command times out, the security group has no inbound rule for port 2222 from your address.

Remove the DNAT rule too. Merge-patch the gateway with `{"spec":{"nat":{"dnat":null}}}`. Check afterwards that `oc --context "$CTX" -n demo-gw get vng demo-gw -o jsonpath='{.spec.nat}'` shows only the `snat` entry.
<!-- ev: shell-dnat -->

## Step 7: Read the result

The ping from the VM to `google.com` goes through the gateway. The result from the VM was:

```text
enp1s0           UP             10.99.0.10/24
default via 10.99.0.1 dev enp1s0 proto static metric 100
Link 2 (enp1s0): 161.26.0.7 161.26.0.8

PING google.com (142.251.20.100) 56(84) bytes of data.
64 bytes from bx-in-f100.1e100.net (142.251.20.100): icmp_seq=1 ttl=112 time=2.21 ms
4 packets transmitted, 4 received, 0% packet loss
rtt min/avg/max/mdev = 1.865/2.029/2.211/0.149 ms
```

The VM holds `10.99.0.10/24`, uses `10.99.0.1` as its default route and uses the VPC resolvers. It resolved `google.com` and received four of four replies.
<!-- ev: l2-result -->

## Fix problems

| Symptom | Cause | Fix |
|---|---|---|
| `missing … manage-infrastructure-nat` when the gateway is created | IAM grant c is missing | Grant it, as in step 3 of the prerequisites page |
| The gateway is `Ready` and the router pod reaches nothing | The uplink VNI is not attached | Build and install the current operator. Check `ibmcloud ks vni ls` for your VLAN |
| `AttachVNI: either cluster or node must be provided` | The client sent the wrong field. The API wants `node`, not `worker` | Build and install the current operator |
| Egress from the router pod fails and the routes and NAT rules look right | The uplink has no floating IP | Set `uplink.floatingIP.enabled: true`. The subnet's public gateway does not serve a VNI with infrastructure NAT off |
| The VM resolves names and has no TCP or ICMP | You are testing through the guest agent | Get a real shell (step 6) |
| SSH to the floating IP times out | The security group has no inbound rule | Add the rule from step 6, limited to your address |
| The gateway works, then breaks after a node drain | A stale pinned attachment | Build and install the current operator. It re-attaches when the pod moves |

Table 1. Problems and fixes.

## Next steps

Clean up with [Delete ROVS VPC CNI resources in the right order](./08-teardown.md).

This tutorial does not cover public address range ingress ([Route inbound traffic to a ROVS VM with a PAR](./05-gateway-ingress-par.md)), `MultiNetworkPolicy` enforcement, east-west traffic between two Layer2 VMs, or the gateway's DHCP and firewall settings.

## Where these come from

- `pkg/controller/networkgateway/` and `pkg/rovs/client.go` in the source files of this series for the combined gateway and router and the ROVS attach model.
- The operator code in `pkg/controller/networkgateway/pod.go` for the SNAT address order.
- IBM Cloud VPC floating IPs: [https://cloud.ibm.com/docs/vpc?topic=vpc-about-networking-for-vpc](https://cloud.ibm.com/docs/vpc?topic=vpc-about-networking-for-vpc)
