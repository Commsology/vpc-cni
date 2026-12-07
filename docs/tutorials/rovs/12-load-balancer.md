# Create a VPC load balancer for VMs on a ROVS cluster

Create a VPCLoadBalancer resource that makes an IBM Cloud VPC application load balancer in front of ROVS VMs, with pools that follow your VMs by label.

By the end of this tutorial you will have:

- a private HTTP load balancer in the LocalNet's own VPC subnet, with a redirect rule and a health check;
- a pool whose members are the VMs that carry the label `app=web`;
- a TCP load balancer, and an https listener that reads its certificate from IBM Secrets Manager;
- a reachability report that names any VM whose firewall blocks the load balancer;
- a load balancer in a gateway's router pod that serves UDP and VMs on a network that has no VPC subnet;
- the commands that read each result and delete the load balancers.

You describe who connects, the ports to listen on, and which VMs serve them, by label. The operator makes one VPC application load balancer (ALB) and keeps its pools in step with your VMs.

![Diagram: The VPCLoadBalancer resource web makes an application load balancer in the subnet of network vlan322. Clients send HTTP on port 80 to it, and it sends the traffic to the VMs labelled app=web on port 8080. A second resource, dns, runs in the router pod of gateway gw1, where clients send UDP on port 53 and the pod passes it to the VMs labelled app=dns.](../../images/12-load-balancer.drawio.svg)

[Download the editable diagram](../../images/12-load-balancer.drawio.svg). Grey labels exist before this tutorial and bold labels are created in it. The numbers in the picture are:

1. The `VPCLoadBalancer` resource `web` that you apply (step 1).
2. The VPC application load balancer with an http listener; its pool takes the VMs whose labels match (steps 1 and 2).
3. The gateway engine in the router pod, which serves UDP (step 7).
4. The `VPCLoadBalancer` resource `dns` that the gateway engine serves (step 7).

## Before you begin

- The operator runs on the cluster, and the account is set up as [Prepare a ROVS cluster for the VPC CNI operator](00-prerequisites.md) describes.
- A CUDN (ClusterUserDefinedNetwork) with a VPC subnet exists and selects your namespace. The examples call it `vlan322` and the namespace `my-ns`. [Give a ROVS LocalNet VM internet egress with VPC CNI](01-localnet-vm-egress.md) builds one.
- At least two `VPCVirtualMachine` resources in `my-ns` carry the label `app=web`, have an address on `vlan322` and serve HTTP on port 8080 and the path `/health`.
- For step 7, a `VPCNetworkGateway` named `gw1` exists in the load balancer's namespace.
- `kubectl` points at the cluster.

## Terms used in this tutorial

- **VPCLoadBalancer:** the operator's resource (short name `vlb`) that describes one load balancer: who connects, the listeners, the pools and the members.
- **Application load balancer (ALB):** the IBM Cloud VPC load balancer type that handles HTTP, HTTPS and TCP. The operator makes one ALB for each resource.
- **Listener:** the port and protocol on which the load balancer accepts connections.
- **Pool:** a group of members that share one protocol, one balancing algorithm and one health check.
- **Member:** one VM address and port in a pool.
- **Exposure:** who may connect. `public` gives the load balancer a public address, `vpc` gives it a private address, and `segment` serves VMs on a network.
- **LocalNet:** an OVN-Kubernetes network that bridges VMs to a VLAN of the VPC, so each VM has a VPC subnet address.
- **Layer2 network:** a network that exists only inside the cluster and has no VPC subnet.
- **Gateway engine:** a load balancer that runs inside a `VPCNetworkGateway`'s router pod instead of in the VPC. It uses HAProxy for TCP, HTTP and HTTPS and `nft` rules for UDP.
- **HAProxy:** open-source load-balancing software.
- **`nft`:** the Linux packet-filter command that the gateway engine uses for UDP.
- **IBM Secrets Manager:** the IBM Cloud service that stores certificates. The ALB reads its certificates from it.
- **CRN:** the cloud resource name, the unique ID of an IBM Cloud resource.
- **Distributed firewall:** the operator's firewall rules for VMs, applied by OVN.
- **BFF:** the service behind the console. It writes the resource when you use the console form.

## Step 1: Create a private HTTP load balancer

Apply a `VPCLoadBalancer` that listens on port 80, redirects `/old` and sends everything else to the VMs labelled `app=web`.

```yaml
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCLoadBalancer
metadata: {name: web, namespace: my-ns}
spec:
  exposure: vpc
  placement:
    network: vlan322
  listeners:
    - name: http
      protocol: http
      port: 80
      pool: web
      rules:
        - name: old-site
          match: {path: /old}
          action: redirect
          redirectURL: https://www.example.com/
          redirectCode: 301
  pools:
    - name: web
      protocol: http
      algorithm: round_robin
      persistence: cookie
      members:
        selector: {matchLabels: {app: web}}
        network: vlan322
        port: 8080
      monitor:
        type: http
        path: /health
```

Save it as `web.yaml` and run `kubectl apply -f web.yaml`. The fields mean this:

- `exposure` is required and has no default, so a typo cannot put a VM on the internet. Only `public` gives the load balancer a public address. Changing `exposure` between `public` and `vpc`, or changing `placement`, deletes the load balancer and makes a new one, so its address changes.
- `placement.network` names a CUDN that selects `my-ns`. Its VPC subnet hosts the ALB. Instead, `placement.subnetID` names a VPC subnet of the cluster's VPC and zone.
- `listeners[].protocol` is `tcp`, `http` or `https`. UDP is a gateway case (step 7).
- `rules` exist on http and https listeners only. They run in order. A rule matches on `host`, `path` (a prefix) or a `header` and `headerValue`, and its `action` is `forward`, `redirect` or `reject`. A listener is made together with its rules, so a `reject` rule is in force from the first request.
- `pools[].algorithm` is `round_robin`, `weighted_round_robin` or `least_connections`. `persistence` is `none`, `source_ip` or `cookie`.
- `members.selector` picks VPCVirtualMachines in `my-ns` by label. `members.network` is the VM interface whose address is used. `members.port` is the port that the VMs serve.
- `monitor.type` is `tcp`, `http` or `https`. The health check defaults are `intervalSeconds: 5`, `timeoutSeconds: 2` and `maxRetries: 2`.

The VPC accepts one change at a time on a load balancer, so the operator makes one change per pass, about every 15 seconds. A change of several parts takes a few passes.

<!-- ev: lb-private-http -->

## Step 2: Read the result

Read the resource. `vlb` is its short name.

```bash
kubectl -n my-ns get vpcloadbalancer
kubectl -n my-ns get vlb web -o yaml
```

The status fields mean this.

| Field | Meaning |
|---|---|
| `status.phase` | `Pending` (the network has no VPC subnet yet), `Provisioning`, `Ready`, `Degraded` (a member fails its health check, or a VPC call failed), `Failed` (refused; the message names the field) |
| `status.engine` | `vpc-alb` |
| `status.vpcLoadBalancer` | the VPC ID and name, `hostname`, `privateIPs`, `publicIPs`, `provisioningStatus`, `listeners` (`http/80`) |
| `status.pools[].members[]` | each member's `vm`, `address`, `port`, `weight` and `health` (`ok`, `faulted`, `unknown`) |
| condition `EngineReady` | the VPC load balancer is active |
| condition `MembersReachable` | the report in step 5 |

The phase reaches `Ready` and both members show `health: ok`. A client in the VPC that calls the load balancer on port 80 gets a 200 answer, and a client that calls the path `/old` is redirected. The load balancer works inside the LocalNet subnet itself, and the VPC makes an application load balancer when the operator sends no profile.

<!-- ev: lb-ready -->

### How members are chosen

- A VM is a member when it is a `VPCVirtualMachine` in the load balancer's own namespace, its labels match `members.selector`, and it has an address on `members.network`. A VM in another namespace is never a member.
- An empty `selector` (`{}`) picks no VMs. Use it for a pool of static members only.
- Members carry a weight only in a `weighted_round_robin` pool (`members.weight`, default 50). The VPC refuses a weight for other algorithms. In a weighted pool a VM that is being deleted stays at weight 0 until it is gone, so open connections finish. In other pools it leaves the pool at once.
- A static member must be inside the VPC subnet of a network that selects the namespace, or inside a range the admin allows (`loadBalancer.staticMemberCIDRs` in the chart). It may not be another namespace's VM. Without these rules a public load balancer could expose another team's VM or the cluster's own worker nodes.

When a member is relabelled so that it no longer matches, the pool drops to one member, the status follows, and clients still get answers. When a member stops, its health is `faulted`, the phase is `Degraded` and names the VM, and clients still get answers. When it starts again, the phase returns to `Ready`.

## Step 3: Create a TCP load balancer

Apply a second resource. One ALB carries HTTP, HTTPS and TCP listeners together, and each listener needs its own port. `securityGroupIDs` is optional and lists security groups of the cluster's VPC. `maxConnections` limits the connections of the listener. `static` lists fixed members next to the label-selected ones.

```yaml
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCLoadBalancer
metadata: {name: db, namespace: my-ns}
spec:
  exposure: vpc
  placement: {network: vlan322}
  securityGroupIDs: [r010-...]
  listeners:
    - {name: pg, protocol: tcp, port: 5432, pool: pg, maxConnections: 2000}
  pools:
    - name: pg
      protocol: tcp
      members:
        selector: {matchLabels: {app: pg}}
        network: vlan322
        port: 5432
        static:
          - {address: 10.250.3.40}
      monitor: {type: tcp}
```

Read the status as in step 2.

## Step 4: Add an https listener

The ALB reads certificates from IBM Secrets Manager only. Name the certificate in `listeners[].tls.secretsManagerCRN`. Three things must be in place first.

1. The Secrets Manager instance is on the admin's allow-list, `loadBalancer.allowedSecretsManagerInstances` in the chart. The list is empty by default, which refuses every https listener, so a team cannot serve another team's certificate.
2. An IAM service authorization exists from VPC load balancers (source service `is`, resource type `load-balancer`) to that Secrets Manager instance.
3. The role of that authorization can read secret payloads. Writer is the narrowest role the console offers that does so; SecretsReader is not offered for load balancer sources. Reader alone reads only metadata, and the load balancer then fails with `Certificate instance CRN ... is not authorized`.

With these in place, an https listener serves the certificate and answers 200 over https. With `persistence: cookie`, a client that keeps its cookie stays on one member and a client without the cookie alternates between members. Replacing a pool's members, by adding one and removing the member that a client was pinned to, dropped no requests, and a 100 MB download in flight to the removed member finished with 200.

<!-- ev: lb-https -->

## Step 5: Check that the VMs admit the load balancer

For each VM member, the operator checks that the security groups on the VM's interface and the distributed firewall both admit the load balancer's private addresses on the member port. If not, the condition `MembersReachable` is `False` and the message names the VM, for example:

```text
web-1: the firewall does not admit the load balancer on port 8080
```

The operator only reports. It never changes a VM's security groups or firewall rules. Read the `privateIPs` field under `status.vpcLoadBalancer` and add an allow rule for those addresses, as you would in NSX-T.

## Step 6: Use the console

Open **VPC Networking > Infrastructure > Load balancers**.

- The list shows each load balancer, who connects, its phase, its address and how many members are healthy.
- **Create load balancer** appears only for users who may change VPC networking. The form asks first who connects: **The internet**, **The VPC** or **VMs on a network**. "In a gateway" picks the gateway, its network and an optional address, and offers UDP and the source address that the VMs see.
- Each pool shows the VMs that its labels pick now, by the same rule as the operator: the load balancer's namespace, every label, and an address on the pool's network. A pool without labels takes no VMs.
- A public load balancer needs a second confirmation. Changing who connects on an existing load balancer also asks first, because the VPC load balancer is rebuilt and its address changes.
- The form does not edit listener rules or static members. It keeps them and lists them. Change them with `kubectl`.
- The detail page reads member health live from the VPC. If the VPC cannot be read, it shows the operator's last record and says so.
- The BFF writes the resource with its own identity, after it asks the cluster whether you may create, change or delete load balancers in that namespace. If you cannot do it with `kubectl`, you cannot do it here.
- On the Topology tab a load balancer is a chip beside the internet, with a line to each member VM. In a VM's path view, each listener that sends to the VM is a hop. A member that fails its health check shows as **Blocked**.

## Step 7: Serve UDP or VMs on a network through a gateway

A VPC load balancer cannot send UDP to a LocalNet VM: the ALB has no UDP, and the VPC network load balancer accepts only virtual servers as members. So a `udp` listener moves the whole load balancer to the gateway engine. With `engine: vpc-alb` it is refused with the reason.

The gateway engine runs in a `VPCNetworkGateway`'s router pod. It serves three cases that a VPC load balancer cannot:

- **VMs on a network** (`exposure: segment`), including a Layer2 network with no VPC subnet.
- **UDP**, for VMs, VPC clients and internet clients.
- **The client's own address** at the VMs (`sourceNAT: transparent`).

It adds no cloud bill. A load balancer uses it when it names a gateway, when `exposure` is `segment`, when a listener is `udp`, or with `engine: gateway`. Apply this resource. `placement.gateway` is a `VPCNetworkGateway` in this namespace, `placement.network` is one of its networks, and `vip` is optional: empty uses the gateway's own address.

```yaml
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCLoadBalancer
metadata: {name: dns, namespace: team-a}
spec:
  exposure: segment
  placement:
    gateway: gw1
    network: l2a
    vip: 10.1.0.10
  listeners:
    - {name: dns, protocol: udp, port: 53, pool: dns}
  pools:
    - name: dns
      protocol: udp
      members:
        selector: {matchLabels: {app: dns}}
        network: l2a
        port: 53
      monitor: {type: udp}
```

The UDP monitor uses ICMP. Use `tcp` for a TCP connect. Read the result:

```bash
oc -n team-a get vlb dns -o jsonpath='{.status.phase} {.status.engine} {.status.gateway}{"\n"}'
```

The output shows the phase, the engine and the gateway name.

<!-- ev: lb-gateway-engine -->

Where the load balancer listens:

- With `segment` and `vpc`: on `placement.network`, at `vip` or the gateway's own address there. VPC clients reach it only when the network is reachable from the VPC: a LocalNet network, or a Layer2 network with a gateway VPC route.
- With `public`: on the gateway's floating IP. Leave `network` and `vip` empty.

Rules that the gateway applies:

- The gateway must be in the load balancer's namespace.
- The members' network must be one of the gateway's networks.
- A `vip` may not be in the gateway's DHCP pool, a DHCP reservation, or an address that a VM or a lease holds: the router would answer for another machine's address. A `vip` on a LocalNet network is refused for now; leave it empty to use the gateway's address there. Pick VIPs from a range that no VM uses.
- Two load balancers cannot share an address, protocol and port; the older keeps it. Ports 53 and 67 on the gateway's own address belong to DNS and DHCP, and a public port may not be one that a gateway port forward uses.
- Names, paths, hosts and header values are checked strictly (no spaces, quotes or `#`), because they are written into the router's configuration.
- HTTPS reads its certificate from a Secret of type `kubernetes.io/tls` in the namespace (`tls.secretRef`). Secrets Manager is for VPC load balancers only.
- UDP pools cannot use least connections, cookies or the proxy protocol.

A VM becomes a member as in step 2 or, on a network without IPAM, by the gateway's DHCP lease for the VM's MAC address. A MAC address that two running VMs hold, or that has two leases, is trusted for neither.

How the gateway engine behaves:

- A change reaches the router in about 90 seconds, because the kubelet copies the ConfigMap on its own schedule. HAProxy reloads in place and keeps open connections.
- Adding or removing an HTTPS certificate restarts the router pods, one at a time on a gateway with high availability. Renewing a certificate in the same Secret does not.
- UDP is spread by the client's source port: each new flow goes to a member, in even shares (weights in proportion). With `persistence: source_ip` a client stays on one member. The nodes have no module for strict turn-taking.
- Only the active router serves. A failover moves the VIP with the other segment addresses. Open TCP connections through HAProxy drop; UDP flows go on.
- Load balancer traffic passes the gateway's own firewall. The members' firewall and security groups still apply, and the status reports a member that they block.
- With `sourceNAT: transparent` the members must send their replies through the gateway. The status warns when the gateway does not hand out its own address by DHCP on their network.
- Upgrading the operator recreates each router pod once.
- Health in the status is the router's report, refreshed every minute.

## Step 8: Delete the load balancers

Delete each resource.

```bash
kubectl -n my-ns delete vlb web db
kubectl -n team-a delete vlb dns
```

Deleting a `VPCLoadBalancer` deletes only a VPC load balancer with the name that the operator gives it (`rovs-<cluster>-lb-<namespace>-<name>-<hash>`). Any other load balancer is left in place, and the event `LeftBehind` names it. After a delete, the VPC no longer lists the load balancer.

## What the operator refuses

Every refusal sets the phase `Failed` before any VPC change, and the message starts with the field. A load balancer that already exists keeps serving the last accepted spec, and the message says so. One change still goes through: if the spec no longer says `public`, a public load balancer is deleted. The table lists the refusals.

| Refused | Why |
|---|---|
| a `placement.network` that does not select the namespace | the network belongs to other teams |
| a `placement.subnetID` or `securityGroupIDs` outside the cluster's VPC | another VPC's objects |
| a static member outside the namespace's networks and the admin's ranges | see "How members are chosen" |
| a certificate from an instance not on the allow-list | see step 4 |
| a listener pool or rule pool that does not exist; two listeners on one port; two listeners or pools with one name | the VPC would refuse it later, with a worse message |
| https without `tls.secretsManagerCRN`; rules on a `tcp` listener; a rule with no match; a redirect without a URL | the same |
| `monitor.expectedCodes` on a VPC load balancer | a VPC health check cannot set expected codes |
| `placement.vip`, `sourceNAT`, `backupPool`, `tls.secretRef` or a `udp` monitor with `engine: vpc-alb` | they belong to the gateway engine (step 7) |
| more than 10 listeners, 10 pools, or 10 rules on a listener | VPC quotas |

## Quotas

A region holds 50 load balancers. A load balancer holds 10 listeners and 10 pools. A pool holds 50 members. A listener holds 10 policies, and a policy holds 10 rules. These are VPC quotas. The gateway engine keeps the same listener and pool limits.

## Where these come from

- `test/e2e/rovs/lb.sh`, `lb-gw.sh`, `lb-gw-fip.sh` and `lb-gate.sh`: the live tests of the load balancer cases.
- `api/v1alpha1/vpcloadbalancer_types.go`: the `VPCLoadBalancer` fields and the rules the operator refuses.
- IBM Cloud, [Load balancers for VPC](https://cloud.ibm.com/docs/vpc?topic=vpc-load-balancers): the VPC load balancer.

## Next steps

- Delete the Secrets Manager authorization and certificates from step 4 if you no longer need them.
- [Connect ROVS VMs to another site with a VPC site VPN](10-site-vpn.md) connects the cluster to another site.
- [Run one Active and one Standby site on ROVS clusters](13-multi-site.md) keeps the same VM ranges at two sites.
