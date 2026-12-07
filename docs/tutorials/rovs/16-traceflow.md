# Trace a VM network path with the ROVS VPC CNI console

Ask whether a packet can go from one VM to a target and where it stops, worked out from the rules. An administrator can then send one real test packet.

By the end of this tutorial you will have:

- a rules-based trace from a VM to a target, with every hop listed and a verdict of allowed, blocked or Cannot tell;
- an understanding of the site VPN hops that a trace adds;
- the real test packet switched on, with its two admission policies in the cluster;
- one real test packet sent from the gateway of the source VM, with its result next to the trace.

![Diagram: The administrator opens a trace in the console, which judges the path from the rules. For a real test packet the console asks to run one nc or ping command in the router pod of the gateway behind the source VM, and the admission policy checks it. The router pod sends one packet to the target address.](../../images/16-traceflow.drawio.svg)

[Download the diagram](../../images/16-traceflow.drawio.svg) to open and edit it in draw.io. Grey labels were there before this tutorial. Bold labels are used here.

1. The rules-based trace, judged by the console (steps 1 and 2).
2. The admission policy `<release>-traceprobe`, which limits what the console may run (steps 3 and 4).
3. The router pod of the gateway, which sends the one real packet (step 5).

## Before you begin

- The operator and the console are installed with the Helm chart `deploy/helm/rovs-vpc-cni-lite`, as in [Prepare a ROVS cluster for the VPC CNI operator](00-prerequisites.md). The release is called `rovs-vpc-cni-lite` in the commands.
- Two VMs, or a VM and an address, to trace between. For the real test packet, the source is a Layer2 VM behind a gateway that has an uplink. [Route a ROVS Layer2 VM to the internet through a gateway](02-l2-gateway-egress.md) builds one.
- You sign in to the console with a user that holds the console admin role for steps 3 to 5. Step 1 and the rules-based trace are closed to tenant users.
- `<context>` is the kube context of the cluster.

## Terms used in this tutorial

- **Hop:** one place on the path where a rule can allow, deny, forward or change a packet. A hop is an OVN policy, the gateway firewall or NAT, a VPC security group, a network ACL, a route, or a Transit Gateway.
- **Verdict:** the result of a trace: allowed, blocked, or Cannot tell. Cannot tell means a hop that matters could not be checked.
- **Transit Gateway:** an IBM Cloud VPC service that connects VPCs. A trace to a target beyond the VPC adds a hop for it.
- **VPCSiteVPN:** the operator's resource for a site VPN. Its status holds the state of each connection.
- **Route mode and policy mode:** the two ways a managed site VPN decides what to send into the tunnel. In route mode a VPC route sends traffic to the VPN connection. In policy mode there is no route, and the connection's peer networks decide.
- **Gateway (pod) VPN:** a site VPN that runs in the gateway's router pod, not as a managed VPC VPN.
- **Router pod:** the pod of a `VPCNetworkGateway` that forwards, translates and filters the VM's traffic.
- **NAT:** network address translation. The gateway can give a VM's packets another source address, such as a floating IP.
- **Reset:** a TCP reply that closes a connection attempt. A target that sends one is reachable and has the port closed.
- **`traceprobe`:** the right `create` on `vpcnetworking/traceprobe`. Only the console admin role carries it, and only when the real test packet is switched on.
- **`pods/exec`:** the Kubernetes right to run a command inside a pod.
- **Admission policy:** a rule that the cluster API server applies to a request before it stores the object or runs the command.

## Step 1: Run a rules-based trace

The trace answers "do the rules allow it". It sends nothing and changes nothing.

1. Open **Observe**, then **Trace**. Or choose **Trace** on a VM in Topology.
2. Give a source, a target (a VM or one address) and a packet: TCP or UDP with a port, or ping.
3. Read the list of hops.

The page lists every hop in order: OVN policies, the gateway firewall and NAT, VPC security groups, network ACLs and routes, and for a target beyond the VPC the Transit Gateway. Each hop says allow, deny, forward or not checked, and names the rule. If a hop that matters could not be checked, the verdict is Cannot tell, never Allowed.

## Step 2: Read the site VPN hops

When a path leaves through a site VPN, the trace adds a hop for the tunnel. Nothing about the peer site is checked. The state comes from the VPCSiteVPN status that the operator keeps, so the trace asks the VPC for nothing new and needs no new permission.

- **Managed VPN, route mode.** A VPC route whose next hop is a VPN connection gives a `vpnConnection` hop. It names the VPCSiteVPN and the connection and reports the connection's state from the VPCSiteVPN status. Only `Up` carries traffic. `Down`, `Connecting` and `Disabled` block, with the VPN's own message. The hop also checks that the destination is in the connection's peer networks. A source outside the VPN's local networks is a note only, because the route sends traffic in, not the local networks.
- **Managed VPN, policy mode.** There is no route. When the destination is in a policy connection's peer networks, the hop appears after the route hop. A source outside the local networks blocks, because the policy pair does not match. If a Transit Gateway also announces the address, the VPN wins and the Transit Gateway is not consulted.
- **Gateway (pod) VPN.** The tunnel hop uses the connection's own state when the VPN reports it, not the phase of the whole VPN. It blocks a source outside the VPN's local networks. The local side of a translate entry counts as local.

The hop says "not checked" with the reason, and the verdict is Cannot tell, when the connection has not reported a state, when no VPCSiteVPN owns the connection ID, or when the site VPNs could not be listed.

## Step 3: Switch the real test packet on

The real test packet answers a different question: not "do the rules allow it" but "did a packet get there". It is off by default.

```yaml
traceflow:
  probe:
    enabled: true
```

```bash
helm upgrade rovs-vpc-cni-lite deploy/helm/rovs-vpc-cni-lite --reuse-values \
  --set traceflow.probe.enabled=true --kube-context <context>
```

The upgrade adds the `traceprobe` right to the console admin role. It adds `get` and `create` on `pods/exec` to the console's service account, cluster-wide, because RBAC cannot narrow them to one pod label. It adds the admission policies and the BFF setting `TRACE_PROBE=true`. The router image must contain `ping` and `nc`. The router image that the chart ships has both.

## Step 4: Check the admission policies

Two policies limit the console's right to run a command.

```bash
oc --context <context> get validatingadmissionpolicy <release>-traceprobe <release>-traceprobe-owner
```

The command lists both policies.

- `<release>-traceprobe` lets the console's service account run only the two fixed commands, with or without the one source address, in a container named `gateway`, with no stdin and no terminal, in a pod whose name starts with `vng-` or `vngb-`. The commands are shown in step 5. The address is one IPv4 address checked as the console checks it. A port is 1 to 65535.
- `<release>-traceprobe-owner` lets only the operator create a pod that carries a gateway's name and UID as its owner, or name the `vng-router` service account. Nobody but the operator may change the owner references, the container images or the ephemeral containers of such a pod. The console execs only in a pod that a gateway owns, so another user cannot make the console run a command in a pod that they created.

The console also checks the owner itself. It runs a command only in a pod whose controller reference is the gateway's own kind, API version, name and UID. Labels and names alone are not trusted.

## Step 5: Send one real test packet

After a trace, send one packet and compare it with the verdict.

1. Run a trace from a Layer2 VM behind a gateway, as in step 1.
2. Choose **Send one real test packet** and confirm.

The console runs one command in the router pod of the gateway that the source VM sits behind. It runs the command in the container `gateway`.

- TCP: `nc -z -w 3 [-s <source>] <address> <port>`. This makes one connection attempt and sends no data.
- Ping: `ping -n -c 1 -W 3 [-I <source>] <address>`. This sends one echo request.

`<source>` is the address that the gateway's NAT gives the VM's own packet to that destination, when the router holds it: the floating IP, a public address range address or a one-to-one address. Without it a packet to a public address would leave from the uplink's private address, which the VPC does not translate, and would get no answer. When no NAT rule changes the VM's address, or the rule masquerades, the command has no `-s` or `-I` and the router uses its own address.

The result is one of four: reached; refused (the target answered with a reset, so the path is open and the port is closed); no answer; or failed. The console shows it next to the trace with the tag Measured. It compares the result with the verdict for the part of the path that the packet crossed and shows *agrees*, *differs* or *not compared*. The trace's own verdict is never replaced.

The console writes each request, refusal and result to the BFF log with your name, the source, the target, the gateway, the pod and the outcome, in lines that start `audit: traceflow probe`.

## What the real test packet is not

- It is not sent from the VM. It is sent from the gateway's router pod with the address that the gateway gives the VM's packets, or with the router's own address. The hops before the router, the router's forward firewall, and any rule that names the VM's own address are not exercised. The page says so every time.
- A path that does not start behind a gateway, such as a LocalNet VM or the pod network, has no router to send from. The page says "no router on this path" and sends nothing.
- UDP is refused. A datagram with no answer says nothing.
- Running a command inside a VM through the guest agent is not built. It needs the owner's go-ahead.

## Limits that always hold

- One packet to one IPv4 address. No ranges, and no loopback, multicast or broadcast address.
- One packet every 5 seconds, 30 an hour, and one at a time, for each BFF process. A request that is refused for a limit sends nothing. With more than one BFF replica, each has its own caps.
- The BFF never sends a failed or lost run again.
- Administrators only. The route is closed to tenant users, like the trace itself.
- Scheduled traces never send a packet. Only this endpoint does.

## Risks that remain

- The console's service account holds `pods/exec` on every namespace. The admission policy pins the command, the container name `gateway` and a pod name that starts `vng-` or `vngb-`. It cannot see a pod's labels or owner, so the owner check is in the console and in the second policy, as step 4 describes.

## Next steps

To switch the real test packet off, set `traceflow.probe.enabled=false` and run the `helm upgrade` command again. The rules-based trace needs no switch.

- [Alert on gateway and site link faults with ROVS VPC CNI](15-alerts.md) re-runs saved traces on a schedule and alerts when a path is blocked.
- [Capture VM packet headers with the ROVS VPC CNI console](14-traffic-capture.md) records the packets of one VM when the trace and the real packet do not explain a fault.

## Where these come from

- Kubernetes, ValidatingAdmissionPolicy: [https://kubernetes.io/docs/reference/access-authn-authz/validating-admission-policy/](https://kubernetes.io/docs/reference/access-authn-authz/validating-admission-policy/)
- IBM Cloud, Transit Gateway: [https://cloud.ibm.com/docs/transit-gateway](https://cloud.ibm.com/docs/transit-gateway)
