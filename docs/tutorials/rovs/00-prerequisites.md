# Prepare a ROVS cluster for the VPC CNI operator

Grant the IAM permissions, check the platform's network setup, set the operator values and install the VPC CNI operator on a managed ROVS cluster.

By the end of this tutorial you will have:

- your `oc`, `helm`, `virtctl` and `ibmcloud` commands pinned to one cluster and one region;
- a VLAN ID and a subnet range that no other tenant uses;
- the three IAM grants that the operator needs, and the optional grants for multi-site and DNS;
- the operator and the router image running in the namespace `rovs-vpc-cni-lite`;
- a way to get a shell in a guest VM, for every VM topology.

This page applies only to a managed ROVS cluster. For a cluster on a VPC that you own (RYO, `clusterMode: unmanaged`), use [ROVS VPC CNI tutorials for clusters you own (RYO)](../ryo/README.md). The two modes differ enough that mixing them breaks things.

![Diagram: The operator image is built in the ROVS cluster and installed by Helm into the operator namespace. The operator uses the API key of a service ID with three IAM policies to call the VPC and containers APIs. The platform's bridge br-eth1 and bridge mapping vpc-vlans already exist and stay unchanged.](../../images/00-prerequisites.drawio.svg)

[Download the editable diagram](../../images/00-prerequisites.drawio.svg). Grey labels exist before this tutorial. Bold labels are created here.

1. The service ID, with the IAM policies of steps 3 and 4.
2. The operator image, built in the cluster (step 6).
3. The operator, installed from the Helm chart (step 7).

## Before you begin

- You have a ROVS cluster and `cluster-admin` access to it.
- You have the IBM Cloud CLI with the VPC infrastructure plug-in, `oc`, `helm` and `virtctl`.
- You have the service ID that the operator uses. Step 6 turns its API key into a Secret named `rovs-vpc-cni-lite-credentials`, key `IBMCLOUD_API_KEY`.
- You can change IAM policies on the account. The IAM grants in steps 3 and 4 are account-level changes that only an account administrator can make.
- You have the operator's source folder on your machine. Clone it from [github.com/commsology/vpc-cni](https://github.com/commsology/vpc-cni). The commands run from its top folder.

The steps use these placeholders. Replace each one once and keep the value.

- `<cluster>` and `<cluster-id>` are the name and the ID of the ROVS cluster.
- `<service-id>` is the IAM service ID that the operator uses.
- `<RESOURCE_GROUP_ID>` is the ID of the resource group that holds your VPC resources.
- `<CLUSTER_ID>` is the cluster ID, the same value as `<cluster-id>`.
- `<values-file>` is the name of your Helm values file, for example `values-example.yaml` in `deploy/helm/rovs-vpc-cni-lite/`. Copy it and edit the copy.

## Terms used in this tutorial

- **ROVS:** Red Hat OpenShift Virtualization Service on IBM Cloud. A managed OpenShift cluster that runs virtual machines on bare metal workers. The worker nodes belong to IBM's account, not yours.
- **RYO:** "run your own". A cluster on a VPC that you own. The operator calls this `clusterMode: unmanaged`. On ROVS the mode is `clusterMode: rovs`.
- **Operator:** the controller program that you build from the source folder. It creates VPC subnets, virtual network interfaces and gateways from Kubernetes objects.
- **CUDN:** ClusterUserDefinedNetwork. An OVN-Kubernetes object that defines a network for pods and VMs in chosen namespaces.
- **LocalNet:** a CUDN topology that connects VMs to a physical VLAN, so VMs get addresses from a VPC subnet.
- **Physnet:** the name of a physical network in the OVN bridge mapping. Every LocalNet CUDN names one. On ROVS it is `vpc-vlans`.
- **NNCP:** NodeNetworkConfigurationPolicy. An NMState object that configures host networking such as OVS bridges.
- **VNI:** virtual network interface. A VPC resource that holds a MAC address and a reserved IP address.
- **VLAN attachment:** a VPC resource that binds a VLAN to a bare metal server that you own. ROVS has none, because IBM owns the servers.
- **Containers GraphQL API:** the IBM Cloud Kubernetes Service API that the operator uses on ROVS to attach a VNI to a worker.
- **Service ID:** an IAM identity for a program. The operator signs in with the API key of its service ID.
- **Infrastructure NAT:** a setting on a VNI. When it is on, the VPC translates between the private address and a floating IP. The gateway's uplink VNI turns it off.
- **IP spoofing:** a VNI setting that lets the interface send and receive packets for addresses other than its own. The custom role in step 3 includes the permission to set it.
- **VPCNetworkGateway:** the operator's object for a gateway. One router pod connects networks to each other and, with an uplink, to the VPC.
- **VPCSite:** the operator's object for one site of a multi-site design, such as a production site and a disaster recovery site.
- **Transit Gateway:** an IBM Cloud service that connects VPCs. The service name in IAM is `transit`.
- **Internet Services (CIS):** IBM Cloud Internet Services. The service name in IAM is `internet-svcs`.
- **DNS Services:** IBM Cloud DNS Services, which holds private zones. The service name in IAM is `dns-svcs`.
- **BFF:** backend for frontend. The operator's web service that the console plug-in calls.
- **CRD:** CustomResourceDefinition. The schema of a Kubernetes object type, such as `VPCNetworkGateway`.
- **cloud-init:** the program in a guest that configures it at first boot from data that the VM definition supplies.
- **Serial console:** the text console of a VM. The pod of the VM keeps its output in the container `guest-console-log`.
- **QEMU guest agent:** a program in the guest that the host can ask to run commands.

## Why ROVS differs from RYO

On a managed ROVS cluster the worker nodes live in IBM's account. That single fact causes every difference in Table 1.

| Concern | RYO (`unmanaged`) | ROVS (`rovs`) |
|---|---|---|
| VLAN binding | A VPC `VLANAttachment` resource on a bare metal server that you own | A network attachment through the containers GraphQL API. No VPC VLAN-attachment resource exists |
| `VLANAttachment` object | Full lifecycle | Does nothing |
| CUDN reconciler | Creates VLAN attachments on every bare metal node | Skips them. A ROVS provider ID (`ibm://<account>///<cluster>/<worker>`) yields the cluster ID, not a bare metal server ID |
| LocalNet bridge and physnet | You create an NNCP (`br-localnet`) | The platform already owns it (step 2) |
| Gateway uplink | VPC VLAN attachment | Containers-API attachment pinned to the node of the router pod |

Table 1. How ROVS differs from RYO.

## Step 1: Pin your tools to one cluster and one region

Several sessions on one machine share the kube context and the IBM Cloud target. Another session can change either one while your command runs. Pin both on every command.

```bash
export CTX=<cluster>/<cluster-id>/admin
oc --context "$CTX" get nodes
helm --kube-context "$CTX" list -A
ibmcloud target -r eu-de -g Default
```

`CTX` is the kube context name: cluster name, cluster ID and the user `admin`. The `ibmcloud target` command sets the region and the resource group. Use the region and the group of your VPC. A sudden `not_found` from a VPC command is almost always the wrong region, not a deleted resource.

`virtctl` ignores `--context`. It resolves the server from `current-context` and can dial the wrong cluster. The symptom is `dial tcp <other-ip>:<port>: connect: connection refused` while every `oc --context` command works. Give `virtctl` its own kubeconfig:

```bash
oc config view --raw > /tmp/kc
KUBECONFIG=/tmp/kc oc config use-context "$CTX"
KUBECONFIG=/tmp/kc virtctl version
```

Check that `oc get nodes` lists the nodes of your cluster. The `virtctl version` command prints the server version of the same cluster.

## Step 2: Check the platform network and pick a VLAN and a range

The ROVS `openshift-virtualization` add-on already creates the LocalNet plumbing:

```text
NNCP br-eth1     → OVS bridge br-eth1 with port eth1
                   (nodeSelector ibm-cloud.kubernetes.io/server-type: physical)
NNCP vpc-vlans   → ovn bridge-mapping  localnet "vpc-vlans" → bridge br-eth1
```

The operator's own NNCP would create the bridge `br-localnet` and claim `eth1`. A NIC can be in only one OVS bridge, and the NNCP would re-point the shared `vpc-vlans` mapping. On a shared cluster that breaks the LocalNet of every other tenant. So the values file keeps `nncp.enabled: false`, and every LocalNet CUDN sets `physicalNetworkName: vpc-vlans`. Each CUDN gets its own VLAN through `spec.network.localnet.vlan.access.id`. All CUDNs share the one physnet.

List the platform's NNCPs and the VLANs that other CUDNs already use.

```bash
oc --context "$CTX" get nncp
oc --context "$CTX" get clusteruserdefinednetwork
```

The first command lists `br-eth1` and `vpc-vlans`. The second command shows which VLANs are taken. Pick a VLAN ID from 1 to 500 and a subnet range that nobody else uses. The range must lie inside a VPC address prefix of your zone. On a shared cluster, start the names of your resources with your own initials.
<!-- ev: platform-nncp -->

## Step 3: Grant the three IAM permissions

A fresh deployment hits these permission errors one at a time, and each looks like a different problem. Grant all three before the first install.

**a. Viewer on the resource group.** A platform role on the group itself is required. Editor scoped to the resource group does not replace it. Without it, the operator fails with `CreateSubnet: user does not have access to selected resource group`, or with `...permission to use default resource group` when `VPC_RESOURCE_GROUP_ID` is also unset.

```bash
ibmcloud iam service-policy-create <service-id> \
  --roles Viewer --resource-type resource-group --resource <RESOURCE_GROUP_ID>
```

**b. The `containers-kubernetes` Operator role.** The permission `containers-kubernetes.cluster.operate` is what the VNI attach uses. Without it the operator fails with `Access denied: you do not have the required IAM permission (containers-kubernetes.cluster.operate)`. List the policies to find the policy ID of `containers-kubernetes`, then update it.

```bash
ibmcloud iam service-policies <service-id>
ibmcloud iam service-policy-update <service-id> <POLICY_ID> \
  --roles Manager,Editor,Operator \
  --service-name containers-kubernetes --service-instance <CLUSTER_ID> -f
```

**c. The VNI advanced-network permissions.** Only a `VPCNetworkGateway` needs these, because its uplink VNI sets `enable_infrastructure_nat=false`. The two actions exist only in the `is` Administrator role. A custom role grants them without Administrator on the whole resource group. Without them the operator fails with `The user is missing the following IAM permission: is.virtual-network-interface.virtual-network-interface.manage-infrastructure-nat`.

```bash
ibmcloud iam role-create VNIAdvancedNetworkOperator --service-name is \
  --display-name "VNI Advanced Network Operator" \
  --actions is.virtual-network-interface.virtual-network-interface.manage-infrastructure-nat,is.virtual-network-interface.virtual-network-interface.manage-ip-spoofing \
  --description "Set infrastructure NAT and IP spoofing on VNIs"

ibmcloud iam service-policy-update <service-id> <IS_POLICY_ID> \
  --roles Editor,"VNI Advanced Network Operator" \
  --service-name is --resource-group-id <RESOURCE_GROUP_ID> -f
```

`<IS_POLICY_ID>` is the ID of the service ID's existing policy for the `is` service. Find it with `ibmcloud iam service-policies <service-id>`. The roles `IP Spoofing Operator` and `Bare Metal Advanced Network Operator` look like matches but are not. They cover the `instance` and `bare-metal-server` resource types, not virtual network interfaces.
<!-- ev: iam-grants -->

Check the result with `ibmcloud iam service-policies <service-id>`. The list shows one policy for each grant.

## Step 4: Grant the optional permissions

Skip this step for a single-site cluster without DNS publishing.

**Transit Gateway Editor, for multi-site.** A `VPCSite` with a `link` needs it. The operator adds and removes prefix filters on the gateway's connections and asks for route reports. Limit the grant to the one gateway.

```bash
ibmcloud iam service-policy-create <service-id> \
  --roles Editor --service-name transit --resource-type gateway --resource <TGW_ID>
```

The operator also refuses a gateway that does not carry this cluster's tag. Tag the gateway once for each cluster that uses it.

```bash
ibmcloud tg gateway <TGW_ID> --output json | jq -r .crn
ibmcloud resource tag-attach --tag-names rovs-cluster:<CLUSTER_ID> \
  --resource-id <TGW_CRN>
```

The first command prints the gateway CRN, which is `<TGW_CRN>`. Without the grant, the `VPCSite` readiness shows `read Transit Gateway <TGW_ID>: transit gateway API 403: ...`. Without the tag, it shows `Transit Gateway <TGW_ID> does not carry the tag rovs-cluster:<CLUSTER_ID>`.

With `bff.transitGateway.enabled=true`, the console's trace also reads the gateway. A trace to an address outside the VPC reads the gateway, its two connections, their prefix filters and a route report. It then says whether the filters let the packet through. The BFF uses the same API key, so the service ID needs at least Viewer on the gateway. The route report is made with a create call, so Viewer may be refused for that one call. Which role it needs is not known. Without a grant the trace still runs, and the hop says `not checked: no permission to read the Transit Gateway`.

**Internet Services Writer, for multi-site with public names.** A `VPCSite` with a `dns` block needs it. The Active site points each listed DNS record at its own public address. Writer changes existing records only. It cannot create or delete one, and the operator does not either. Limit the grant to the one CIS instance. Writer is enough to point a record at a new address.

```bash
ibmcloud iam service-policy-create <service-id> \
  --roles Writer --service-name internet-svcs --service-instance <CIS_INSTANCE_GUID>
ibmcloud resource tag-attach --tag-names rovs-cluster:<CLUSTER_ID> \
  --resource-id <CIS_INSTANCE_CRN>
```

Create each record once by hand, with a TTL of 60 seconds, before the first activation. A missing record blocks the site with `DNS record <name> (<type>) is not in zone <zone>; create it once by hand`.

**DNS Services Writer, to publish VM names.** A gateway can write the names of its bound VMs into a DNS Services private zone, so other VPC resources resolve them. The operator's service ID needs the Writer role on that DNS Services instance.

```bash
ibmcloud iam service-policy-create <service-id> --roles Writer --service-name dns-svcs --service-instance <instance-guid>
```

A tenant can edit a gateway spec, but the operator writes with its own key. So the cluster administrator also lists each allowed zone in the chart value `dnsPublish.allow`, as `<instance-guid>/<zone-id>`. The list is empty by default. A zone that is not on the list is refused: `DNSPublished` is `False` with reason `Forbidden`, and nothing is sent to DNS Services. The zone must list the VPC as a permitted network, or the names do not resolve there.
<!-- ev: iam-optional -->

## Step 5: Set the operator values

Set these keys in `deploy/helm/rovs-vpc-cni-lite/<values-file>`. Table 2 explains each one.

| Setting | What it does |
|---|---|
| `clusterMode: "rovs"` | Selects every ROVS path in Table 1. |
| `clusterID` | The ID of your ROVS cluster, the same value as `<cluster-id>`. |
| `vpc.id`, `vpc.region`, `vpc.zone` | The ID, region and zone of the VPC that holds your VPC resources. The values files in the chart folder carry the values of other clusters, so replace all three. |
| `vpc.resourceGroupID` | Required. Without it VPC resources land in the caller's default resource group, which a scoped service ID cannot use. The chart refuses to render when it is unset. |
| `vpc.dnsServers` | Optional override of the resolver addresses. Empty means the operator reads the resolvers that the VPC advertises. |
| `nncp.enabled: false` | Keeps the platform's bridge and bridge mapping (step 2). |
| `gateway.image` | The router image, pinned by digest (step 6). The chart refuses to render when it is unset. |
| `site.name` | Multi-site only. The name of this cluster's site, for example `prod` or `dr`. A `VPCSite` must name the same site. Empty means every `VPCSite` stays `Blocked`. |
| `dnsPublish.allow` | The DNS Services zones that a gateway may publish VM names to (step 4). |

Table 2. Operator settings for ROVS.

LocalNet and Layer2 guests get no DHCP, so the operator writes resolver addresses into their cloud-init. It reads them from the VPC instead of using fixed values. A VPC hands out `161.26.0.10` and `161.26.0.11` for default resolution, but `161.26.0.7` and `161.26.0.8` once DNS Services private DNS is bound. Only the second pair resolves private zones. A fixed pair resolves public names and fails on internal zones.

The operator publishes a VM name only when it is a single label (lowercase letters, digits and hyphens) and only for VMs that the gateway binds with `dhcp.autoReservations`. A VM `vm1` becomes `vm1.<zone name>`. The operator changes only records it made. Each name has a companion TXT record `_vpc-cni-owner.<name>` that holds the owner. A name already taken by a record without it is left alone and reported in the `DNSPublished` condition. Names are removed when the VM goes, when `publish` changes or is removed, and when the gateway is deleted.
<!-- ev: operator-values -->

## Step 6: Create the namespace and the Secret, and build the images in the cluster

The operator, its Secret and its builds all live in one namespace, `rovs-vpc-cni-lite`. Create the namespace first. Then create the API key of the service ID and store it in the Secret that the chart reads. The chart's values `credentials.secretName` and `credentials.apiKeyField` default to `rovs-vpc-cni-lite-credentials` and `IBMCLOUD_API_KEY`.

```bash
oc --context "$CTX" create namespace rovs-vpc-cni-lite --dry-run=client -o yaml | oc --context "$CTX" apply -f -
ibmcloud iam service-api-key-create rovs-vpc-cni-lite-key <service-id> --file operator-key.json
oc --context "$CTX" -n rovs-vpc-cni-lite create secret generic rovs-vpc-cni-lite-credentials \
  --from-literal=IBMCLOUD_API_KEY="$(jq -r .apikey operator-key.json)" \
  --dry-run=client -o yaml | oc --context "$CTX" apply -f -
```

The key file `operator-key.json` holds the API key in the field `apikey`. Keep it out of any repository, and delete it after the Secret exists. Check that the Secret holds a key. The command prints a number greater than zero:

```bash
oc --context "$CTX" -n rovs-vpc-cni-lite get secret rovs-vpc-cni-lite-credentials \
  -o jsonpath='{.data.IBMCLOUD_API_KEY}' | wc -c
```

Next, build the images. The container registry `de.icr.io` in Frankfurt is unreachable from a laptop, even on the VPN. So the images build inside the cluster. Create the build configuration for the operator image once. It is a binary build from the `Dockerfile` in the top folder. Then run `start-build` on its own. When the client is killed during the upload, the build fails with `FetchSourceFailed`.

```bash
oc --context "$CTX" -n rovs-vpc-cni-lite new-build --binary --strategy=docker \
  --name=vpc-cni-lite
oc --context "$CTX" -n rovs-vpc-cni-lite start-build vpc-cni-lite \
  --from-dir=. --follow
```

The build pushes the image to `image-registry.openshift-image-registry.svc:5000/rovs-vpc-cni-lite/vpc-cni-lite:latest`, the repository that the chart's `image.repository` value names.

Gateway pods use a separate router image, built from the folder `router/` in the same way. Build it once, and again whenever `router/` changes.

```bash
oc --context "$CTX" -n rovs-vpc-cni-lite new-build --binary --strategy=docker \
  --name=vpc-cni-lite-router
oc --context "$CTX" -n rovs-vpc-cni-lite start-build vpc-cni-lite-router \
  --from-dir=router --follow
oc --context "$CTX" -n rovs-vpc-cni-lite get istag vpc-cni-lite-router:latest \
  -o jsonpath='{.image.metadata.name}'
```

The last command prints the `sha256` digest of the router image. Set `gateway.image` in the values file to this value, with the digest in place of `<digest>`:

```text
image-registry.openshift-image-registry.svc:5000/rovs-vpc-cni-lite/vpc-cni-lite-router@sha256:<digest>
```

The install fails without it. The chart lets pods in any namespace pull this image, through `gateway.imagePullFromReleaseNamespace`. The image holds no secrets.
<!-- ev: image-build -->

## Step 7: Apply the CRDs and install the operator

Helm never upgrades the files in the `crds/` folder. A plain `helm upgrade` leaves the old CRDs in place, and the API server silently drops any new field, for example `members` on a Tenant. On a first install with Helm 4, `helm upgrade --install` also fails with `CustomResourceDefinition … not ready. status: Unknown`. So apply the CRDs first, then run Helm without them. `make deploy` runs both in this order.

```bash
oc --context "$CTX" apply --server-side --force-conflicts -f deploy/helm/rovs-vpc-cni-lite/crds/
helm --kube-context "$CTX" upgrade --install rovs-vpc-cni-lite deploy/helm/rovs-vpc-cni-lite \
  -n rovs-vpc-cni-lite -f deploy/helm/rovs-vpc-cni-lite/<values-file> --skip-crds
oc --context "$CTX" -n rovs-vpc-cni-lite rollout restart deploy/rovs-vpc-cni-lite
```

`--server-side --force-conflicts` lets the apply take over fields that an earlier apply set. `--skip-crds` stops Helm from applying the CRDs a second time. The rollout restart makes the operator pods use the image that step 6 built.

Check that the deployment `rovs-vpc-cni-lite` is available:

```bash
oc --context "$CTX" -n rovs-vpc-cni-lite get deploy rovs-vpc-cni-lite
```
<!-- ev: crds-install -->

## Step 8: Choose how to get a shell in a guest

A shell in a guest is the hard part, and the way in depends on the VM topology.

| VM topology | How to get in |
|---|---|
| LocalNet (VPC-fabric IP) | `virtctl ssh`, with the scratch kubeconfig from step 1. It worked on one cluster and timed out on another with `Connection timed out during banner exchange`. |
| Layer2 only | `virtctl ssh` and `virtctl port-forward` cannot reach it, because the IP is an OVN overlay address. Use a gateway DNAT rule and a temporary security-group rule ([Route a ROVS Layer2 VM to the internet through a gateway](./02-l2-gateway-egress.md), step 4). |

Table 3. Ways into a guest.

A method that works for every topology is a probe that runs inside the guest and writes its results to the serial console. Put it in the VM's cloud-init `userData`, with a systemd service and timer that run it at boot and every 2 minutes (`OnBootSec=60`, `OnUnitActiveSec=120`). Inline cloud-init data is limited to 2048 bytes, so keep the probe small.

```yaml
write_files:
  - path: /usr/local/bin/e2e-probe
    permissions: "0755"
    content: |
      #!/bin/bash
      out() { echo "E2E $(date -u +%H:%M:%S) $*" > /dev/ttyS0; }
      out route "$(ip route show default | tr '\n' ';')"
      out dns "$(resolvectl dns | tr -s ' ' | tr '\n' ';')"
      ping -c 3 -W 2 -q 1.1.1.1 >/dev/null && out "ping PASS" || out "ping FAIL"
      out egress "$(curl -sS --max-time 8 https://1.1.1.1/cdn-cgi/trace | grep ^ip=)"
```

Read the results from the console log of the VM's launcher pod. `<ns>` is the namespace of the VM, and `<virt-launcher-pod>` is the name of its launcher pod.

```bash
oc --context "$CTX" -n <ns> logs <virt-launcher-pod> -c guest-console-log | grep -a '^E2E'
```

The output has one `E2E` line for each `out` call of the probe.

Do not use the QEMU guest agent as a test channel. SELinux confines it to `virt_qemu_ga_t`, so `guest-exec` cannot run `ping`, open sockets or read `/tmp` files. DNS lookups do work through it, because `systemd-resolved` is a separate daemon that SELinux does not confine. A DNS lookup through the agent can therefore pass while the guest has no network.
<!-- ev: guest-shell -->

## Next steps

To remove everything that a scenario created, run [Delete ROVS VPC CNI resources in the right order](./08-teardown.md) after any scenario.

- [Give a ROVS LocalNet VM internet egress with VPC CNI](./01-localnet-vm-egress.md) puts a VM on a LocalNet CUDN with a public gateway.
- [Route a ROVS Layer2 VM to the internet through a gateway](./02-l2-gateway-egress.md) puts a VM on a Layer2 network behind a `VPCNetworkGateway`.
- [Run one Active and one Standby site on ROVS clusters](./13-multi-site.md) uses a `VPCSite` with the grants from step 4.

## Where these come from

- The chart in `deploy/helm/rovs-vpc-cni-lite/` of the source files of this series for the operator values, the required settings and the CRD order, and `hack/release-images.sh` there for the build configuration pattern.
- IBM Cloud IAM service policies: [https://cloud.ibm.com/docs/account?topic=account-serviceidpolicy](https://cloud.ibm.com/docs/account?topic=account-serviceidpolicy)
