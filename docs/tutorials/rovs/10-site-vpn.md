# Connect ROVS VMs to another site with a VPC site VPN

Create a VPCSiteVPN object that makes one IBM VPC VPN gateway, one connection to a peer site and the routes that send the peer's networks into the tunnel.

By the end of this tutorial you will have:

- a pre-shared key in a labelled Secret;
- a `VPCSiteVPN` object that makes a VPC VPN gateway, one connection to a peer site and, in route mode, one VPC route for each peer network;
- the two public addresses of the gateway, to give to the peer site;
- the commands that disable a connection, change its key and delete the gateway.

**The VPN gateway bills while it exists.** Deleting the `VPCSiteVPN` object deletes the gateway, its connections and its routes.

![Diagram: A peer VPN device at 203.0.113.10, with the peer network 192.168.50.0/24 behind it, connects by a dashed line, connection hq, to a VPC VPN gateway in route mode. The gateway sits in the VPCSubnet vpn-gw inside the IBM Cloud VPC, next to the Secret hq-psk that holds the key. A VPC route for 192.168.50.0/24 points at the gateway.](../../images/10-site-vpn.drawio.svg)

[Download the diagram](../../images/10-site-vpn.drawio.svg) to open and edit it in draw.io. Bold labels are created in this tutorial and grey labels are the peer site, which you run.

1. The Secret that holds the pre-shared key.
2. The VPC VPN gateway, made from the `VPCSiteVPN` object.
3. One connection for the peer site.
4. The route that sends the peer network into the tunnel. Route mode makes it.

## Before you begin

- The operator is installed and `kubectl` is signed in to the cluster. [Prepare a ROVS cluster for the VPC CNI operator](00-prerequisites.md) covers the access that the operator needs.
- A `VPCSubnet` named `vpn-gw` of /28 or larger exists in the namespace. The VPN gateway uses it. A VPC allows one route-mode VPN gateway for each zone.
- You know the public address of the peer VPN device, and the networks behind it. This tutorial uses `203.0.113.10` and `192.168.50.0/24` as examples.

The steps use these placeholders. Replace each one once and keep the value.

- `my-ns` is the namespace of the `VPCSubnet` and the objects in the steps.
- `hq` is the name of the `VPCSiteVPN` object, its connection and the peer site.
- `hq-psk` is the name of the Secret that holds the key.

## Terms used in this tutorial

- **VPN gateway:** the IBM VPC resource that ends the tunnels on the VPC side.
- **Connection:** one tunnel definition from the gateway to one peer site: peer address, peer networks and key.
- **Peer site:** the other end of the VPN: a data centre or office network whose VPN device you run.
- **Route mode:** the VPN gateway mode that sends traffic by VPC routes. The operator makes one route for each peer network. The other mode is policy mode, which selects traffic by network pairs and needs `localNetworks`.
- **Pre-shared key (PSK):** the shared secret that both ends use to set up the tunnel.
- **`VPCSiteVPN`:** the operator's resource that describes a gateway and its connections. Its short name is `vsv`.
- **Routing table:** the VPC table that holds the routes. The operator uses the default routing table of the VPC unless a spec names `routingTableID`.
- **Rekey:** the periodic replacement of the keys of an open tunnel.

## Step 1: Make the pre-shared key

The operator reads a pre-shared key only from a Secret that has the label `vpc.rovs.ibm.com/psk=true`. Without the label the connection waits and its status names the label. The key never appears in the `VPCSiteVPN` object. It sits only in the Secret.

```bash
kubectl -n my-ns create secret generic hq-psk --from-literal=key="$(openssl rand -hex 24)"
kubectl -n my-ns label secret hq-psk vpc.rovs.ibm.com/psk=true
```

The first command makes the Secret with a random key. The second command adds the label. Give the same key to the operator of the peer site.

## Step 2: Make the VPCSiteVPN object

Describe the gateway and its connection. `peerNetworks` lists the networks behind the peer. It must not be `0.0.0.0/0`.

```yaml
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCSiteVPN
metadata: {name: hq, namespace: my-ns}
spec:
  mode: route                  # or policy (then localNetworks is required)
  subnetRef: vpn-gw            # the VPCSubnet for the gateway
  connections:
    - name: hq
      peerAddress: 203.0.113.10        # an IPv4 address or a host name
      peerNetworks: [192.168.50.0/24]  # not 0.0.0.0/0
      pskRef: {name: hq-psk, key: key}
```

Apply it with `kubectl apply -f <file>`.

`mode`, `subnetRef` and `gatewayID` cannot change after creation. To use an existing gateway, set `gatewayID`. The operator then makes only the connections and routes, and never deletes the gateway.

## Step 3: Read the status and tell the peer

Read the phase and the public addresses.

```bash
kubectl -n my-ns get vsv hq
kubectl -n my-ns get vsv hq -o jsonpath='{.status.publicIPs}'
```

The first command shows the phase and the zone. The phase is `Provisioning`, `Ready` or `Failed`. The second command prints the two public addresses of the gateway. Give both to the peer site. Each connection shows `Up`, `Down` or `Disabled` with a message. One refused connection does not stop the others. The console shows the same under **Security → Site VPN**.
<!-- ev: status -->

## Step 4: Disable or enable a connection

Set `enabled: false` on a connection. The connection goes down and its routes go away. Set it back to `true` and they return.

```yaml
    - name: hq
      enabled: false
```

Apply the object again. The connection shows `Disabled`.

## Step 5: Change the key

Change the key in the Secret.

```bash
kubectl -n my-ns create secret generic hq-psk --from-literal=key="$(openssl rand -hex 24)" \
  --dry-run=client -o yaml | kubectl apply -f -
```

The operator sends the new key to the connection within about five minutes. A tunnel that is up keeps its old key until it rekeys. The tunnel stays up only if you also change the key at the other site. A Secret that is gone leaves a live connection as it is.
<!-- ev: key -->

## Step 6: Delete the gateway

Delete the object when you no longer need the VPN.

```bash
kubectl -n my-ns delete vsv hq
```

The operator removes the routes before their connection, then the connections, then the gateway it made. It waits while IBM finishes. If the object stays on `Failed`, read the status message. The gateway keeps billing until it is gone.

## How the operator makes routes

Route mode makes one route for each peer network in the default routing table of the VPC, or in `routingTableID`. The routes have names with a generated prefix. They are removed before their connection.

## What the operator refuses

The operator refuses these before it makes any gateway:

- A peer network that overlaps a subnet or an address prefix of the VPC.
- A peer network that overlaps an IBM service range: `161.26.0.0/16` and `166.8.0.0/14`.
- A `routingTableID` that is not on the admin's allow list, is not a table of this VPC, or is the internet-ingress table.

A range that the operator cannot read also stops the check.

A spec that names no `routingTableID` uses the default table of the VPC. To let specs name other tables, an admin lists their IDs in the chart value `siteVpn.allowedRoutingTableIDs`. The list is empty by default, so no other table can be named.

## Who may use a Secret

The cluster refuses a `VPCSiteVPN` that names a Secret in `pskRef` that you may not read. This holds for `kubectl` and for the console service.

- A connection that an edit leaves as it was (same name, `pskRef` and peer) is not checked again.
- A new connection, or one with a new peer, is checked.
- A single change that names more than 28 different Secrets is refused. Split it into smaller changes.
- An admin can switch the check off with `siteVpn.admissionPolicy.enabled=false`.

The label on the Secret is a second guard, not the only one.

## Where these come from

- `test/e2e/rovs/vpn.sh` (run with `MODE=policy` for policy mode) and `vpn-gateway.sh`: the live tests of route mode and policy mode.
- `api/v1alpha1/vpcsitevpn_types.go`: the `VPCSiteVPN` fields and their validation.
- IBM Cloud, [VPN overview](https://cloud.ibm.com/docs/vpc?topic=vpc-vpn-overview): the VPC site-to-site VPN.

## Next steps

Delete the `VPCSiteVPN` object as in step 6 so that the gateway stops billing. The other ROVS scenarios end with [Delete ROVS VPC CNI resources in the right order](08-teardown.md).
