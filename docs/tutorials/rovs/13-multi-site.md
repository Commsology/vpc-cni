# Run one Active and one Standby site on ROVS clusters

Connect a prod and a DR ROVS cluster that hold the same VM ranges, let only the Active site announce them on a Transit Gateway, and swap the Active site.

By the end of this tutorial you will have:

- one `VPCSite` resource on each cluster, with prod Active and DR Standby;
- a Transit Gateway on which the Standby site denies the shared VM ranges with a prefix filter on its own connection;
- a swap that makes DR the Active site, and the command that forces it when the other region is down;
- a check that renders both sites' configuration from Git and compares them;
- optionally, a public DNS name that follows the Active site, a VPN as a backup link, and a heartbeat that demotes a site that is Active at too low an epoch.

Two clusters, prod and DR, hold the same VM ranges. One Transit Gateway connects both VPCs to the rest of the network. Only the Active site may announce the shared ranges on the gateway. The other site denies them with a prefix filter on its own connection. Each cluster has one `VPCSite`. Git holds both. Each operator reads only its own, and the operators never talk to each other.

![Diagram: The prod and DR clusters each have a VPCSite resource, and each connects its gateway to one Transit Gateway through a prefix filter. Prod is Active and runs its gateway live. DR is Standby and holds its gateway back, and its prefix filter denies the shared range 10.240.64.0/24, so only prod announces it. Each site writes a heartbeat to its own Object Storage bucket, and a DNS record points to the Active site.](../../images/13-multi-site.drawio.svg)

[Download the editable diagram](../../images/13-multi-site.drawio.svg). Grey labels exist before this tutorial and bold labels are created in it. The numbers in the picture are:

1. The `VPCSite` resource in each cluster (step 2).
2. The prefix filters on the two Transit Gateway connections (steps 2 and 4).
3. The gateway that the Standby site holds back (step 6).
4. The heartbeat buckets, one per site, which are optional (step 9).
5. The public name that follows the Active site, which is optional (step 7).

## Before you begin

- Both clusters run this operator with `site.name` set: `prod` on one, `dr` on the other. [Prepare a ROVS cluster for the VPC CNI operator](00-prerequisites.md) covers the operator settings.
- Both operators' service IDs have the Editor role on the Transit Gateway, and the gateway carries both cluster tags. Those are account changes that you make yourself; the prerequisites page gives them.
- Both VPCs are attached to the Transit Gateway.
- `CTX` holds the name of the `kubectl` context of the cluster that a command runs against.
- You have the ID of the Transit Gateway, `<TGW_ID>`.

## Terms used in this tutorial

- **Site:** one cluster and its VPC, named by `site.name`.
- **VPCSite:** the operator's cluster-scoped resource (short name `vst`) that says whether this site is Active or Standby and which Transit Gateway link it uses.
- **Active site and Standby site:** the Active site announces the shared ranges and runs its gateways live. The Standby site does neither.
- **Epoch:** a number in the `VPCSite` that you raise by hand on every change of Active site. The operator refuses a lower epoch than the one it applied.
- **Transit Gateway:** the IBM Cloud service that connects VPCs. Each VPC attaches to it through a connection.
- **Prefix filter:** a rule on a Transit Gateway connection that permits or denies an address range. Filters run in order, the first match decides, and `ge` and `le` widen a match.
- **Shared prefixes:** the VM ranges that both sites hold, listed in `spec.link.sharedPrefixes`.
- **Break before make:** a swap in which the old site stops announcing the ranges before the new site starts.
- **Warm and PilotLight:** the two standby modes (`standbyMode`) of a gateway on a Standby site. Warm keeps the router pod running and ready. PilotLight builds nothing until the site becomes Active.
- **Floating IP:** a public address that a VPC attaches to a network interface. It cannot move to another VPC.
- **CIS:** IBM Cloud Internet Services, which hosts the public DNS zone.
- **Kustomize overlay:** a small set of changes that is applied to a shared base of manifests.
- **Route report:** a report from the Transit Gateway of the routes it learned on each connection.

## Step 1: Read the connection IDs

The `VPCSite` names both Transit Gateway connections, so read their IDs first. Each VPC attaches to the gateway with one connection.

```bash
ibmcloud tg connections <TGW_ID>
```

Note the ID of each connection. `<PROD_CONN_ID>` is the connection of the prod VPC, and `<DR_CONN_ID>` is the connection of the DR VPC. Check that both show the status `attached`.

## Step 2: Create a VPCSite on each cluster

On the prod cluster, apply this resource. `name` must equal the cluster's `site.name`. `state` is `Active` or `Standby`. `epoch` starts at 1. `connectionID` is this site's connection, and `peerConnectionID` is the other site's. `sharedPrefixes` lists the VM ranges that both sites hold.

```yaml
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCSite
metadata: {name: site}
spec:
  name: prod
  state: Active
  epoch: 1
  link:
    transitGatewayID: <TGW_ID>
    connectionID: <PROD_CONN_ID>
    peerConnectionID: <DR_CONN_ID>
    sharedPrefixes: [10.240.64.0/24]
```

On the DR cluster, apply the same object with `name: dr`, `state: Standby`, the same `epoch`, and the two connection IDs the other way round. `standbyMode` is `Warm` by default. Set `PilotLight` only by exception.

Read the resource on each cluster. `vst` is its short name.

```bash
oc --context "$CTX" get vpcsite
```

A Standby site denies each shared prefix on its own connection. An Active site makes sure the peer denies them, then removes its own deny. Each site shows the phase `Ready` when it has done this. With the `VPCSite` objects in place, each site's VM answers on `10.240.64.0/24` with its own site name, and a route report from the Transit Gateway lists the range on prod's connection only.

<!-- ev: site-baseline -->

## Step 3: Check that both sites match

Keep one base directory and one small Kustomize overlay per site. The overlays change only per-site values: subnet IDs, security group IDs, floating IP and address range IDs, and the `VPCSite`.

```text
base/              CUDNs, gateways, VMs
overlays/prod/     kustomization.yaml, VPCSite prod, prod IDs
overlays/dr/       kustomization.yaml, VPCSite dr, DR IDs
```

Before you merge a change, render both overlays and compare them with the `sitecheck` target of the operator's repository.

```bash
kubectl kustomize overlays/prod > /tmp/prod.yaml
kubectl kustomize overlays/dr > /tmp/dr.yaml
make sitecheck A=prod=/tmp/prod.yaml B=dr=/tmp/dr.yaml
```

The check exits with 1 when:

- a VM's `ipConfig` differs between the sites;
- a VM uses an automatic address on a LocalNet network (use `mode: static`);
- a gateway address differs on a network that is not LocalNet;
- a network's VLAN, `vpc.rovs.ibm.com/cidr` or Layer2 subnets differ;
- the two `VPCSite` objects do not mirror each other, or both are Active;
- a LocalNet range is held at both sites but is not in `sharedPrefixes`;
- a LocalNet network is held at both sites but has no `vpc.rovs.ibm.com/cidr` annotation (with an existing subnet, set it to the subnet's CIDR).

An object that exists in only one overlay is a warning.

## Step 4: Swap, make DR the Active site

Change both objects in Git, in this order, with a new epoch:

1. Prod: `state: Standby`, `epoch: 2`.
2. DR: `state: Active`, `epoch: 2`.

The order does not matter for safety. The DR operator works break before make:

1. It denies the shared prefixes on the prod connection, once per epoch.
2. It waits 75 seconds, then asks the Transit Gateway for a route report.
3. When the report no longer shows the prefixes on the prod connection, it removes its own deny.

Filter changes take about 40 to 70 seconds to apply on the Transit Gateway, so a swap takes two to three minutes. Check the `VPCSite` on DR.

```bash
oc --context "$CTX" get vpcsite site -o yaml
```

When the swap ends, `status.phase` is `Ready`, `status.lastActivation.seconds` records the time from the first deny to the last removal, and the operator sends a `SiteActivated` event. Route reports during a swap never list the range on both sites. After the swap, the range routes to DR only, prod's connection denies it and DR's does not.

An epoch lower than the one already applied is refused. Always raise it. To swap back, set prod Active and DR Standby with `epoch: 3`.

<!-- ev: swap -->

## Step 5: Force the swap when the other region is down

If the peer's connection cannot be changed, the activation stops at the first step. To go on without it, set the annotation to the current epoch.

```bash
oc --context "$CTX" annotate vpcsite site vpc.rovs.ibm.com/force-activate=2
```

Force skips the route report and the age check. Use it only when the other site cannot announce the ranges. A value for an older epoch does nothing. Force does not skip the check that a Warm site's gateways are ready.

## Step 6: Read what the site waits for

`status.readiness` says in plain words what the site waits for or what blocks it. `status.phase` is `Ready`, `Activating` or `Blocked`.

```bash
oc --context "$CTX" get vpcsite site -o jsonpath='{.status.phase}{"\n"}{.status.readiness}{"\n"}'
```

The table lists each readiness line and what to do.

| Readiness | Meaning | What to do |
|---|---|---|
| `site.name is not set on this cluster` | The chart has no `site.name`. | Set it and upgrade the chart. |
| `this cluster is site "dr"; the VPCSite names "prod"` | The object is for the other site. | Apply the right overlay to this cluster. |
| `the epoch went down from 2 to 1` | Git holds an older epoch. | Raise the epoch. |
| `more than one VPCSite names site dr: dr, dr-copy` | Two objects describe this site. Gateways stay as they are. | Delete one. |
| `Transit Gateway <id> does not carry the tag rovs-cluster:<cluster>` | The gateway is not marked for this cluster. | Tag it, as the prerequisites page describes. |
| `read Transit Gateway <id>: transit gateway API 403: ...` | The service ID has no rights on the gateway. | Grant Editor, as the prerequisites page describes. |
| `this site's connection <id> is <status>, not attached` | This VPC is not attached to the gateway. | Fix the connection. |
| `read the filters on the other site's connection <id>: ...` | An Active site cannot see the peer. | Wait, or force (step 5). |
| `denied <prefix> on connection <id>` | A step ran. | Nothing; the next step follows. |
| `waiting until <time> to request a route report` | The deny on the peer needs time to apply. | Nothing. |
| `waiting for the Transit Gateway route report` | The gateway is building the report. | Nothing. |
| `the other site's connection does not deny <prefix>; ...` | Opening now would let both sites announce. | Nothing, or force if the peer is down. |
| `both sites are Active: the other site holds <prefix>; set one site to Standby` | Both objects say Active. The site that denied first wins; this one waits. | Set one site to Standby in Git. |
| `opened <prefix> on connection <id>` | This site now announces the prefix. | Nothing. |
| `gateway <ns>/<name> is not ready: <message>` | A Warm site is set Active, and one of its gateways is not ready. The other site is not cut off yet. | Fix the gateway. Force does not skip this check. |

`status.link.healthy` is false when either connection is not attached. The operator then sends a `LinkUnhealthy` event.

### Standby modes and the gateways

On a Standby site, each `VPCNetworkGateway` holds back what makes it live. `standbyMode` on the `VPCSite` chooses how much.

| | Warm (default) | PilotLight |
|---|---|---|
| Router pod and uplink VNI | Running and ready | None |
| Floating IP and public address range | Held, not bound | Held, not bound |
| VPC routes and the public range ingress route | None | None |
| Time to go live after the link swap | Seconds | Minutes (the VNI and the pod are built) |

The public addresses do not change between Standby and Active, in both modes. A gateway goes live only when its site is Active and the link swap is done (`status.state` is `Active`). When you set a site to Standby, its gateways hold back at once. A cluster with no `VPCSite` runs its gateways as before. In a test, a gateway went from Warm to Active in 25 seconds and from PilotLight to Active in 46 seconds, and its floating IP kept the same address.

What to read:

- `VPCNetworkGateway` `status.siteHold` is `Warm` or `PilotLight` while held, and empty when live. A PilotLight gateway shows the phase `Held`.
- `VPCSite` `status.gateways` lists each gateway, whether it is ready, and its hold.
- `VPCSite` `status.networksReady` is true when the site is Active and Ready and every gateway is live and ready. A replication tool can wait for it before it starts VMs.

<!-- ev: standby-modes -->

## Step 7: Make a public name follow the Active site (optional)

A floating IP cannot move to another VPC, so the public address changes at failover. Clients follow a DNS name instead. Each site lists its own records and its own targets in its `VPCSite`. The CIS instance must give the operator's service ID the Writer role, and carry the cluster tags, as the prerequisites page describes.

```yaml
spec:
  dns:
    cisInstanceCRN: crn:v1:bluemix:public:internet-svcs:global:a/<account>:<instance>::
    zoneID: <zone id>
    records:
      - name: app.example.com
        type: A
        gateway: {namespace: app, name: gw1}
        ttl: 60
      - name: api.example.com
        type: CNAME
        address: lb-dr.example.net
```

`cisInstanceCRN` and `zoneID` name the CIS instance and the DNS zone. A record with `gateway` takes this site's gateway floating IP. A record with `address` takes a fixed target. `ttl` is the time in seconds that resolvers keep the answer.

When the site is Active and the link swap is done, the operator sets each record to this site's target and sends `PublicNameMoved`. A record on a gateway moves when that gateway is live. A record with a fixed address waits until every gateway is live. A record on a gateway with no `spec.uplink.floatingIP` blocks the site, because it would never get an address.

If someone else changes a record that this site set, the operator sets it back and sends the warning `PublicNameOverwritten`. Check that only one site is Active. A Standby site never writes DNS: the site that becomes Active writes its own targets, so a dead site needs no step. The operator only changes records that exist. It never creates or deletes one, so create each record once by hand. A TTL of more than 300 seconds adds a warning.

`status.publicAddresses` lists each record, this site's target, and whether the record points here. The console's Sites page shows the same. After a swap in a test, the record held the new site's address, public resolvers answered with it, and a hand edit made while a site was Active was set back with a `PublicNameOverwritten` event.

<!-- ev: public-names -->

## Step 8: Add a VPN as a backup link (optional)

The Transit Gateway is the link. A route-based site VPN, from [Connect ROVS VMs to another site with a VPC site VPN](10-site-vpn.md), can back it up. Name its connections in `spec.link.vpnConnectionIDs`, up to four VPC VPN connection IDs.

```yaml
spec:
  link:
    vpnConnectionIDs: ["<VPN_CONNECTION_ID>"]
```

The operator only reports on them. It never changes a VPN connection, a route or a filter for them, and a failed read never blocks the site. `status.link.backup` lists each connection as `up`, `down` or `missing` (no VPN gateway in the VPC has that ID). `up` is true only when all of them are up. While the Transit Gateway link is down, `status.warnings` says whether the VPN backup is up. Routing over the VPN is the VPN's own setting. The operator only tells you whether the VPN is there.

## Step 9: Set up the heartbeat (optional)

Without a heartbeat, the two operators do not talk. If Git leaves both sites Active, the Transit Gateway filters already keep both from announcing the range. The heartbeat adds one thing: a site that is Active at a lower epoch than a live peer acts as Standby by itself. A stale Git entry on the old site then fixes itself the moment the new site is Active.

It fails safe. It can only demote a site. It never makes one live and never changes an epoch. A demotion holds until one of these happens, and nothing else ends it, not a missing beat, an old beat, an unreadable bucket or a beat that the other site did not sign:

- a fresh, signed beat from the other site shows it Standby, or Active at an epoch no higher than this site's (the site then goes live again by the normal swap in step 4);
- someone changes this site's `VPCSite` `state` or `epoch`.

The same epoch on both sites is left to the filters. Failover is still the admin's decision. If the other site is gone and its last beat said Active, the demoted site stays Standby until an admin raises its epoch or forces the activation (step 5). That is the price of never having both sites live.

Each site writes `heartbeat/<site>.json` to its own bucket: its name, the state and epoch its `VPCSite` asks for, and the time, signed with its own Ed25519 key. It reads the other site's bucket and checks the signature, the site name and the age (by default at most 120 seconds, and not more than a minute ahead). The two buckets mean that the key of one site can write only its own beat.

Set it up once, as an admin. The examples are for DR (`dr`) and prod (`prod`); swap the names for the other site.

1. Create two buckets in one Object Storage instance that both clusters reach: `hb-dr` and `hb-prod`.
2. Create one service ID for each site. It may write only its own bucket and read only the other site's bucket.

   ```bash
   ibmcloud iam service-id-create hb-dr
   ibmcloud iam service-policy-create hb-dr --roles Writer --service-name cloud-object-storage \
     --service-instance <COS_INSTANCE_GUID> --resource-type bucket --resource hb-dr
   ibmcloud iam service-policy-create hb-dr --roles Reader --service-name cloud-object-storage \
     --service-instance <COS_INSTANCE_GUID> --resource-type bucket --resource hb-prod
   ibmcloud iam service-api-key-create hb-dr-key hb-dr
   ```

   Check it: with the `hb-dr` key, a write to `hb-prod` must fail with 403.

3. Create a key pair for each site and keep the private part in that site's cluster only.

   ```bash
   openssl genpkey -algorithm ed25519 -out site.pem
   openssl pkey -in site.pem -outform DER | tail -c 32 | base64
   openssl pkey -in site.pem -pubout -outform DER | tail -c 32 | base64
   ```

   The first `openssl pkey` command prints the signing key. The second prints the public key.

4. In each cluster, create the Secret in the operator namespace.

   ```bash
   oc create secret generic site-heartbeat -n rovs-vpc-cni-lite \
     --from-literal=apiKey=<THIS_SITE_API_KEY> \
     --from-literal=signingKey=<THIS_SITE_SIGNING_KEY>
   ```

5. In each cluster's Helm values, set the other site's name, its bucket and its public key (here for DR), then run the Helm upgrade.

   ```yaml
   siteHeartbeat:
     enabled: true
     peerName: prod
     endpoint: https://s3.eu-de.cloud-object-storage.appdomain.cloud
     bucket: hb-dr
     peerBucket: hb-prod
     peerPublicKey: <PROD_PUBLIC_KEY>
   ```

   `bucket` is this site's own bucket and `peerBucket` is the other site's.

A half-set heartbeat, or the same bucket for both, stops the operator from starting, so a site never looks protected when it is not. Switching the heartbeat off clears the demotion.

`status.heartbeat` shows the other site's state, epoch and the time of its beat, whether this site is `demoted`, and a `message` when the bucket or the beat had a problem (`no heartbeat` before the other site's first beat). A demotion adds the warning `Demoted: ...` and the event `SiteDemoted`.

Someone who can write to the other site's bucket and holds a beat that site made in the last two minutes could replay it, and so demote this site. It then stays Standby until an admin acts. They cannot make a site go live, and they cannot forge a beat without a site's private key.

## The console Sites page and the trace

**Infrastructure > Sites** shows each `VPCSite` on the cluster: its state and standby mode, the epoch (set and applied), the link, whether the networks are ready, the last activation, what the site waits for, the gateways and their hold, and any warning. The message "Zonal DR: both sites are in <region>; a region loss takes out both sites" appears when both sites of the pair are in one region. The topology greys a gateway that a Standby site holds back and marks it `Held (Warm)` or `Held (PilotLight)`.

**Activate this site** and **Make this site Standby** ask you to type the site name. Each one sets the state and raises the epoch by one. You need the right to update `VPCSite` objects. The console admin role does not have it, so a cluster admin must grant it. Git holds the site state. If a GitOps tool manages the object, set the same state in Git with an epoch at least as high as the one the console set. If the tool writes back a lower epoch, the site blocks with "the epoch went down" and keeps its applied state.

The operator sends these events on the `VPCSite` and exports these metrics.

| Event or metric | When |
|---|---|
| `SiteActivated` | The site became Active (after the link swap). |
| `SiteDeactivated` | A site that was Active is now Standby. |
| `SiteReadinessLost` | A gateway that was ready is not ready now. |
| `BothSitesActive` | Both sites are set Active; this one waits. |
| `LinkUnhealthy` | A connection of the link is not attached. |
| `site_state{site}` | 1 while the site is Active, 0 while Standby. |
| `site_activation_seconds` | How long each activation took. |
| `site_link_healthy{site}` | 1 while both connections are attached. |

With `--set bff.transitGateway.enabled=true`, a console trace to an address outside the VPC, for example a VM at the other site, adds a Transit Gateway hop. It reads the gateway that your `VPCSite` link names and finds the connection that announces the address. It reports whether that connection's prefix filters permit the prefix: filters run in order, the first match decides, `ge` and `le` widen a match, and the connection's default (permit or deny) applies when none matches. It also judges this site's own connection for the reply. The hop names the gateway, the connection and the filter that decided.

The trace never waits for the gateway. The first trace after the BFF starts says the data is still loading, so trace again in a minute. The data is read again every 5 minutes. If the BFF may not read the gateway, or no `VPCSite` names one, the hop says so (`not checked: no permission ...`, `no Transit Gateway ...`) and the verdict is Cannot tell. The network beyond the gateway is never checked, and neither are VPN backup links.

## Where these come from

- `test/e2e/rovs/multisite-*.sh`: the live tests of the site link, swap, DNS names and console.
- `api/v1alpha1/vpcsite_types.go`: the `VPCSite` fields, standby modes and heartbeat settings.

## Next steps

Deleting a `VPCSite` leaves every prefix filter on the Transit Gateway in place, and the ranges keep routing to whichever site was Active. To remove the filters, list them and delete each one.

```bash
ibmcloud tg prefix-filters <TGW_ID> <CONN_ID>
ibmcloud tg prefix-filter-delete <TGW_ID> <CONN_ID> <FILTER_ID>
```

Then delete the heartbeat buckets, service IDs and Secret from step 9 if you set them up.
