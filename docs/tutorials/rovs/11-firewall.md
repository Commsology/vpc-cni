# Control VM traffic with the ROVS VPC CNI firewall

Tag VMs, write ordered allow and deny rules between groups of tagged VMs, and let the operator enforce them at each VM's network port on a ROVS cluster.

By the end of this tutorial you will have:

- VMs that carry a label, and `WorkloadGroup` objects that select them;
- a `FirewallPolicy` that allows one group to reach another on one port, and a default deny for the group that receives the traffic;
- the commands and console page that show whether each rule is enforced;
- optional connection logging, an optional VPC security group layer, and rules on the pod network and on primary user-defined networks;
- the limits of each layer, and the size at which the VPC layer stops being exact.

The operator turns your rules into `MultiNetworkPolicy` objects on each VM's port, or `NetworkPolicy` objects for a primary network. Traffic between two VMs on one network is filtered, as well as traffic to and from outside hosts. OVN enforces these policies on LocalNet ports.

![Diagram: Two WorkloadGroups, web and db, select VMs by the label tier. A FirewallPolicy named web-to-db allows TCP 5432 into db. The operator generates OVN rules at the port of VM db-1. VM web-1 reaches VM db-1 on TCP 5432 through those rules, on a LocalNet network inside the IBM Cloud VPC. An optional VPC security group is shown in grey.](../../images/11-firewall.drawio.svg)

[Download the diagram](../../images/11-firewall.drawio.svg) to open and edit it in draw.io. Bold labels are created in this tutorial and the grey label is the optional VPC layer.

1. VMs that carry a label.
2. Groups that select the VMs by label.
3. Ordered rules between groups.
4. The OVN rules that the operator writes for the VM port.

## Before you begin

- The operator is installed and the cluster has `MultiNetworkPolicy` switched on. With it off, every rule shows `NotEnforceable: multi-network policy is off`.
- Two or more `VPCVirtualMachine` objects exist on a LocalNet network. [Give a ROVS LocalNet VM internet egress with VPC CNI](01-localnet-vm-egress.md) builds one.
- `kubectl` is signed in to the cluster. [Prepare a ROVS cluster for the VPC CNI operator](00-prerequisites.md) covers the sign-in and the access that the operator needs.

The steps use these example names. Replace each one with yours.

- `my-ns` is the namespace of the VMs. `web-1` and `db-1` are two VMs. `tier` is the label key.
- `web` and `db` are the names of the groups. `web-to-db` and `default-deny` are the names of the policies.

## Terms used in this tutorial

- **`WorkloadGroup`:** a cluster-scoped object that selects VMs by label, namespace, network or fixed address ranges. Its short name is `wlg`.
- **`FirewallPolicy`:** a cluster-scoped object that holds ordered rules for the VMs of the groups it applies to. Its short name is `fwp`.
- **Category and sequence:** a policy belongs to one category (`Emergency`, `Infrastructure`, `Environment`, `Application` or `Default`) and has a sequence number inside it. Rules run in category order, then by sequence, then by the order in the list.
- **`appliedTo`:** the groups whose VMs get a policy's rules. The field has no value that means "everything".
- **Peer:** the other end of a rule: a group, a CIDR or `any`.
- **`MultiNetworkPolicy`:** the object that filters traffic on a secondary network of a VM. The operator writes one for each rule set.
- **`NetworkPolicy`:** the standard Kubernetes object. The operator uses it on a primary network.
- **OVN:** the network layer of the cluster, OVN-Kubernetes. It filters at the VM's port on the worker.
- **LocalNet network:** a network that bridges the cluster to a VLAN of the VPC. Its VMs have a VPC network interface.
- **VPC security group:** a VPC resource that filters before traffic reaches the worker. It only allows.
- **Primary network:** the network a VM uses by default: the pod network, or a primary user-defined network (UDN or CUDN).
- **`IPAMClaim`:** an object that OVN-Kubernetes writes to hold a VM's address on a user-defined network that keeps its addresses.
- **ACL:** an access control rule. OVN writes its rules as ACLs.
- **Fail closed:** when something is unknown, traffic is denied rather than allowed.

## Step 1: Tag the VMs

Put a label on each `VPCVirtualMachine`. The group selects on this label. Put it on the `VPCVirtualMachine`, not on the KubeVirt VM that it makes. A KubeVirt VM that no `VPCVirtualMachine` owns uses its own labels (step 8).

```bash
kubectl -n my-ns label vpcvirtualmachine web-1 tier=web
kubectl -n my-ns label vpcvirtualmachine db-1 tier=db
```

Each command prints that the object is labelled.

## Step 2: Make the groups

A group selects VMs by label. A group with no selector selects no VMs.

```yaml
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: WorkloadGroup
metadata: {name: web}
spec:
  selector: {matchLabels: {tier: web}}
  # namespaces: [my-ns]                  # optional limit; empty means all
  # networks: [vlan250]                  # optional limit to these network names (step 8)
  # cidrs: [192.168.0.0/24]              # optional fixed IPv4 ranges, not VMs
```

Make a second group named `db` with `tier: db`. Apply both with `kubectl apply -f <file>`.

A VM with no address yet is listed as `pending` and is left out of every rule until it has one. A group with a bad address is not Ready, and every policy that names it is invalid.

## Step 3: Write the policies

A policy holds rules. The first policy allows the `web` group to reach the `db` group on TCP port 5432. The second policy denies everything else that reaches `db`.

```yaml
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: FirewallPolicy
metadata: {name: web-to-db}
spec:
  category: Application      # Emergency, Infrastructure, Environment, Application, Default
  sequence: 1                # lower runs first; unique inside a category
  appliedTo: [db]            # the groups whose VMs get these rules
  rules:
  - name: web-to-db
    action: allow            # allow or deny
    direction: in            # in, out or both
    peers: [{group: web}]    # one of group, cidr or any
    services: [{protocol: TCP, port: 5432}]   # empty means all protocols, ICMP included
---
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: FirewallPolicy
metadata: {name: default-deny}
spec:
  category: Default
  sequence: 0
  appliedTo: [db]
  defaultAction: deny
  acknowledge: true          # required for a deny: it blocks every VM it applies to that no rule allows
```

`acknowledge: true` is required because the deny blocks every VM that it applies to and that no rule allows. `defaultAction` is only for the `Default` category. Any other category refuses it.

The first rule that matches decides. With no `Default` policy, traffic that no rule matched is allowed. If more than one `Default` policy applies to a VM, any deny wins. `cidr: 10.0.0.5/24` means the whole `10.0.0.0/24`, because host bits are masked.

## Step 4: Read the result

Read the state of each policy and each rule.

```bash
kubectl get fwp
kubectl get fwp web-to-db -o jsonpath='{.status.rules}'
kubectl get wlg web -o jsonpath='{.status.members}'
kubectl get multi-networkpolicy -A -l vpc.rovs.ibm.com/managed-by=firewall
```

The first command shows the category, the sequence and whether each policy is Ready. The second shows, for each rule, the layer, the state, the objects made and the reason. The third shows who is in the group and their addresses. The fourth lists the generated `MultiNetworkPolicy` objects.

A rule is `Enforced`, `Pending` or `NotEnforceable`, always with the reason. `Pending` means that a peer has no address, or that no VM matches `appliedTo`. For a VM on a primary network, read `kubectl get networkpolicy -A -l vpc.rovs.ibm.com/managed-by=firewall`.

In the console, **IBM VPC Networking → Security → Firewall** lists every rule in running order.

- The **Enforced by** column shows where each rule runs: `OVN` (blue), `VPC SG` (green), or `Gateway` (grey, the gateway's own rules, read-only).
- A rule enforced nowhere is red and at the top. A suspended policy, a rule switched off and a rule the operator has not reported yet are grey. A rule that misses a layer it asked for says "Partly enforced".
- Click a chip for the state, the reason and the generated objects. The hand-written policies are under the **Raw OVN policies** link.
- **Create policy** opens an editor. Before you save, "Where this will be enforced" lists each layer per network, members that have no address yet, the error the operator would give, and any policy that saving would take out of enforcement.
- **Groups** lists each group's members and the policies that use it. A group in use cannot be deleted. Each Networked VM page has a **Firewall** card with the rules that hit that VM, inbound and outbound.

Changes are saved as you, so your cluster permissions decide what you can change.
<!-- ev: scenario -->

## Step 5: Suspend a policy

Set `spec.suspended: true` on a policy. The operator removes its objects on the next pass and the policy stays. A group that a policy names cannot be deleted until the policy is gone.

```bash
kubectl patch fwp web-to-db --type=merge -p '{"spec":{"suspended":true}}'
```

The rules of the policy show as not enforced after the next pass.

## Step 6: Log connections (optional)

OVN-Kubernetes reads its logging setting from the Namespace and ignores it on the policy objects that the operator generates. So logging is per namespace, not per rule. Set `spec.logging` on a policy to log every connection of every VM in each namespace that holds a VM the policy applies to.

```yaml
spec:
  appliedTo: [db]
  logging:
    allow: notice   # level for allowed connections
    deny: alert     # level for denied connections
```

Each level is one of `alert`, `warning`, `notice`, `info` or `debug`. Leave one out to not log that verdict. On a cluster, the annotation on a generated policy object left the ACLs at `log=false` and the audit log empty. The same annotation on the Namespace set the ACLs to `log=true` and produced both kinds of line.
<!-- ev: logging -->

What the setting does:

- **Every VM in the namespace is logged,** including VMs the policy does not name and connections that no rule decides. Check how busy the namespace is before you switch it on.
- **The operator sets annotations on the Namespace.** It sets `k8s.ovn.org/acl-logging` and marks the Namespace with `vpc.rovs.ibm.com/acl-logging-owner`. When no active policy asks for logging in that namespace any more (the setting is removed, or the policy is suspended or deleted), the operator removes both annotations and the lines stop.
- **Two policies in one namespace add up.** For each verdict the more verbose level wins.
- **A logging setting you made yourself is never changed.** If the Namespace already has an `acl-logging` annotation without the owner marker, the operator leaves it alone. The policy condition `LoggingApplied` is `False` and names the namespace. Remove your annotation if you want the policy to manage it.
- **Only OVN is logged.** The VPC security group has no logging here.

OVN writes the lines on the node that hosts the VM, in `/var/log/ovn/acl-audit-log.log`. Read them with this command. Allowed connections appear as `verdict=allow severity=notice`, and denied ones as `verdict=drop severity=alert`, with the levels you set.

```bash
oc adm node-logs <node> --path=ovn/acl-audit-log.log
```

`<node>` is the worker that hosts the VM.

## Step 7: Also enforce at the VPC (optional)

OVN filters at the VM port on the worker. A VPC security group filters before the traffic reaches the worker. To get both for a rule, set `enforce` on the rule. The default is `Auto`, which means OVN only.

```yaml
  rules:
  - name: web-to-db
    action: allow
    direction: in
    peers: [{group: web}]
    services: [{protocol: TCP, port: 5432}]
    enforce: PerimeterToo
```

The operator makes one security group for each network, named `rovs-<cluster>-fwsg-<network>-<hash>`. Only an inbound rule can ask for it. Outbound traffic stays open at the VPC, and OVN still filters it. The operator's service ID needs the right to list and create VPC security groups. The status shows a second layer, `VPC SG`, on each marked rule. It says what each VM was created with, from the network interface objects. It does not read the VPC.

Only a LocalNet network can have this group. On any other network (a Layer 2 or Layer 3 network, the pod network or a primary user-defined network) the VMs have no VPC interface. The `VPC SG` layer then reports `NotEnforceable`, with the network kind in the reason, for example `network default is the pod network: its VMs have no VPC interface`. No group is made, and OVN still enforces the rule. If the operator cannot read the kind of a network, it treats it as not LocalNet, and a group it made earlier is left as it is.

A VM gets the group when it is created, because the VPC does not let a running VM change its groups. The behaviour follows from that.

- A new VM on a network where a marked rule applies waits until the group exists and holds the rules for it. Its status says `Provisioning` and names the group. Then it is created with the group. This includes the first VM that a marked rule applies to: the firewall builds the group when it sees that VM.
- A VM created before the group existed shows the rule as `Pending`, and the reason names the VM. It gets the group when you create it again.
- If the network's group allows all inbound traffic, a new VM does not wait and does not get the group, because the group would open it wider than the VPC default.
- If you list security groups yourself on a VM, the firewall group is added to your list. With no list, the firewall group stands alone, because the VPC default group would allow more.
- If the operator cannot read the VPC when it creates a VM interface, the pass fails and retries. It does not create the interface without the group.

When a rule stops asking for the VPC layer, the operator opens the group first and then deletes it. The VPC refuses to delete a group that a VM still uses, so the group stays open until that VM is gone. While any policy is invalid or in conflict, no group is opened or deleted. A suspended policy does retire its group.

## How the VPC group is built

- **It holds every inbound allow on the network, not only the marked rules.** All VMs on a network share one group. A group that held only the marked rules would block traffic that OVN allows. So the group is never narrower than OVN.
- **Where the VPC cannot say it exactly, the group allows more.** The VPC has no SCTP, so an SCTP allow becomes "all protocols" for that peer. OVN narrows it.
- **If one VM on the network accepts all inbound traffic, the group allows all inbound traffic.** The status says which VM. The same happens when there are more than 248 inbound rules. The VPC limit is 250 rules for one group. The group keeps one place for its outbound rule and one place free, so it can always gain the "allow all" rule before it loses the others. The group is never written half-way.
- **Rules are not merged.** Each allowed peer address counts once for each port. 248 rules fill one group, and then it is opened.

Limits of this layer:

- A new VM waits for the firewall. If the firewall cannot build the group (no VPC access), a VM on that network stays `Provisioning` until it can. It is never created without the group.
- Every new VM interface needs the operator to read the VPC security groups. If the read fails, no interface is made and the pass retries.
- While any policy is invalid or in conflict, VPC groups are frozen. A frozen group can be narrower than OVN for a while, and no group is retired anywhere.
- With no VPC access, existing groups keep their last rules. The status says `NotEnforceable`.
- A group is the operator's by its generated name only. Do not make a group by hand with a name that starts `rovs-<cluster>-fwsg-`.
- The VPC layer is inbound only, with no deny, and only on LocalNet. A security group only allows. Network access control lists, which can deny, are not used: OVN already enforces every rule, deny included, and an access control list would only make the VPC copy exact where the group has to open.

## Step 8: Apply rules on the pod network and primary networks

Rules also apply to a VM's primary network: the pod network, or a primary user-defined network (UDN or CUDN). The rule syntax, order, deny and groups are the same as on a secondary network. Only the object that enforces them differs: a `NetworkPolicy` instead of a `MultiNetworkPolicy`. On a primary UDN, OVN applies a `NetworkPolicy` to the UDN, so one kind of object serves both. Find them with the command.

```bash
kubectl get networkpolicy -A -l vpc.rovs.ibm.com/managed-by=firewall
```

The command lists the generated `NetworkPolicy` objects.

A primary UDN or CUDN must keep its addresses. OVN-Kubernetes writes `IPAMClaim` objects only when the network has persistent IP addresses. Set this on the network, under its `layer2` (or `layer3`) block. Without it, every VM on that network stays `pending`, and is denied all traffic while a policy governs it.

```yaml
    ipam:
      lifecycle: Persistent
```

Which VMs are members:

- A `VPCVirtualMachine` is a member on each network it names, and also on its primary network while its VM is running and the running instance has a `pod: {}` network.
- A running plain KubeVirt `VirtualMachine` that no `VPCVirtualMachine` owns is a member on its primary network. Its own `metadata.labels` are the labels that the groups select on.
- The running instance decides, not the VM template. Editing the template changes nothing until the VM restarts.
- A stopped VM is not a member on its primary network. It sends no traffic, so it holds no rule `Pending`. When it starts, it is `pending` until its address is known.

A VM made by a `VPCVirtualMachine` that has a pod network used to have that network open. Now, if a group matches the VM and has no `networks` limit, the rules apply on its pod network too. To keep the old behaviour, add `networks:` to the group and leave out `default`.

## How the operator names the network and finds the address

Network names:

- `default` is the pod network.
- `<namespace>/<name>` is a primary UDN or CUDN, for example `team-a/blue`. The namespace is part of the name because two namespaces can each have a UDN called `blue`.
- In a group's `networks` limit, a bare `blue` also matches a primary UDN `<namespace>/blue` in any namespace. Only the limit does this. Peers always use the full name.
- A group member counts on a port only when both the network name and its kind (primary or secondary) match. A secondary network called `default` is never mixed up with the pod network.

The namespace decides which network a VM is on:

- A namespace without the label `k8s.ovn.org/primary-user-defined-network` is on the pod network.
- A namespace with the label is on its one primary `UserDefinedNetwork`. If it has none, it is on the one primary `ClusterUserDefinedNetwork` whose `namespaceSelector` matches the namespace. With no candidate, or more than one, the VMs in that namespace stay `pending`.

The address comes from one place for each network:

- On the pod network, it is the address that the kubelet wrote on the launcher pod that KubeVirt lists as active.
- On a primary UDN or CUDN, it is the address in the VM's `IPAMClaim`, which OVN-Kubernetes writes. A claim counts only when the VM that exists now owns it. If two VMs' claims hold one address, neither gets it. Nothing else is trusted: not the pod annotation, not the address the VM instance reports, and not the guest agent.

The operator fails closed. While the network or address of a running VM is not known, the VM is a `pending` member with no address. If its namespace's network is not known either, it counts as on every network that a group's `networks` limit names, so a limited group still holds it. If any policy governs the VM (an enabled rule, allow or deny, or a default deny), the operator gives it a `NetworkPolicy` that denies all its traffic in both directions until the address is known, whatever the rules say. Every rule of that policy reads `Pending: address not known for <namespace>/<vm>; all its traffic is blocked until it is`. If no policy governs the VM, it gets no object.

## Limits on primary networks

- **`NetworkPolicy` objects add up.** If another `NetworkPolicy` in the namespace allows traffic to the same VM, that traffic passes even when a firewall rule denies it. The same holds for `MultiNetworkPolicy`.
- **On the pod network, an egress rule that restricts the VM also restricts DNS.** Allow the cluster DNS pods if the VM needs names.
- **A live migration on the pod network changes the VM's address.** Peers that name it get the new address within seconds, not at once.
- **A plain KubeVirt VM on a secondary network** that no `VPCVirtualMachine` made is not covered.
- **There is no VPC layer** on the pod network or a primary UDN.
- **On a primary CUDN, group peers in other namespaces are not used.** A deny rule that names them reports `Pending`.
- **A VM that just started is closed until its address is known,** even when its rules only allow traffic. This usually takes seconds.
- **If the operator cannot read the VMs, namespaces, networks or claims** (for example a missing permission after an upgrade), it keeps the existing `NetworkPolicy` objects as they are and still updates secondary networks. It shows the error as `Pending` on the rules that reach a primary network.

## When something is wrong

- **An invalid policy gives nothing, except its default deny.** A typo in a rule (an unknown group, a reversed port range, a duplicate rule name) makes the policy `Invalid`. None of its rules apply. If it is a `Default` policy with `defaultAction: deny`, the VMs it names stay closed while you fix it. A deny rule in an invalid policy does not apply, so fix `Invalid` first.
- **A rule with nobody to talk to is `Pending`, not `Enforced`.** If a deny names a group that matches no VM on a network, the deny does nothing there. The status says `no peer address on <namespace>/<network>`.
- **A group whose selector cannot be parsed is `Invalid`,** and so is every policy that names it.
- **A hand-written `MultiNetworkPolicy` that denies one direction only** loses the replies to the VM's own traffic in the other direction. OVN on a LocalNet port tracks connections only for a direction with an allow rule. The rules that the operator generates write both directions, an open one as "allow all", so they do not have this fault.
- **Someone with edit rights on a namespace can change or delete the generated rules.** The next pass, within a minute, puts them back. A guard that blocks such edits does not exist.

## What the firewall cannot do

- **No reject, no FQDN or L7 rules, no ICMP type.** Rules are allow or deny on TCP, UDP and SCTP ports. ICMP is allowed only by a rule with no services that nothing denies in part.
- **IPv4 only.** An IPv6 address is refused.
- **Existing connections keep going** after a new deny. OVN applies it to new ones.
- **VMs pick up a tag change within a pass.** Allow up to a minute.
- **Large sets are long.** "Everything except a few hosts" compiles to a list of CIDRs, about 32 for one excluded host.

## What a group of 200 VMs measured

A scale run used one LocalNet with 200 VMs in ten groups, ten policies of five rules each and one default deny. The VMs were added in steps of 50, 100 and 200.

| What | At 50 VMs | At 100 VMs | At 200 VMs |
|---|---|---|---|
| Creating the new VMs, until all have an address | 712 s | 1162 s | 2328 s |
| Then, until every group lists them | 11 s | 11 s | 23 s |
| Then, until every rule is `Enforced` | 0 s | 1 s | 1 s |
| Generated rule objects / address entries | 10 / 147 | 10 / 297 | 10 / 597 |
| OVN rules (ACLs) on each host | 359 | 359 | 359 |
| Operator CPU / memory (leader) | 17m / 157 Mi | 21m / 186 Mi | 40m / 223 Mi |
| Host CPU (highest of three) | 7% | 6% | 7% |

Table 1. Time and load as the VM count grew.
<!-- ev: scale -->

At 200 VMs:

- Deleting and applying all eleven policies again took 11 to 23 seconds until every rule was `Enforced`.
- Moving one VM to another group by its tag took 11 to 12 seconds until its new peer's rule held its address.
- Traffic was allowed and blocked as the rules say. No generated rule changed over 70 seconds. The operator did not restart.
- OVN keeps peer addresses in address sets, so its rule count did not grow with the VMs. Before the run each host had 324.

What the run showed:

- Creating VMs is the slow part, not the firewall. Each new VM took about 23 seconds, one after another, mostly for its VPC network interface. 200 VMs took about 70 minutes to build. The firewall caught up within half a minute.
- The VPC layer opens at this size. The marked rule's group needed about 600 rules, so it allows all inbound traffic and reports `NotEnforceable` with the numbers. OVN still enforces every rule.

## Where these come from

- `test/e2e/rovs/firewall.sh`, `firewall-l2.sh`, `firewall-primary.sh`, `firewall-gate.sh` and `firewall-scale.sh`: the live scenarios behind the results.
- `api/v1alpha1/firewallpolicy_types.go` and `workloadgroup_types.go`: the policy and group fields.
- `pkg/controller/firewall/`: how the operator builds the rules and the VPC security group.

## Next steps

To switch the firewall off, delete the policies. The operator then removes the `MultiNetworkPolicy` and `NetworkPolicy` objects that it made (label `vpc.rovs.ibm.com/managed-by: firewall`, name starting `fw-`) and nothing else.

When you no longer need the scenario, follow [Delete ROVS VPC CNI resources in the right order](08-teardown.md).
