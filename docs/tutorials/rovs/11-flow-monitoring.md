# Monitor VM network traffic with flow monitoring on ROVS

Switch on flow monitoring on a ROVS cluster, read who talks to your VMs in the console, and copy the flow records to IBM Cloud Logs, Splunk, QRadar or IPFIX.

By the end of this tutorial you will have:

- a list of the cluster's internal address ranges, read from the cluster;
- flow monitoring switched on, with one flow agent on every worker and one flow collector with a 7-day store;
- the console pages that show each VM's conversations and the busiest conversations in the cluster;
- optionally, a copy of the records in IBM Cloud Logs, Splunk, IBM QRadar or an IPFIX collector;
- the command that removes the store volume when you switch flow monitoring off.

Flow monitoring records the traffic of your VMs and shows it in the console. It answers "who talked to this VM, on which port, and how much". It records numbers (bytes, packets, connections). It never records what the packets hold.

It is off by default. When you switch it on, a program runs on every worker and sees every packet that leaves or enters a VM.

![Diagram: A VM on a bare metal worker sends packets to the flow agent on that worker. The agent sends one record for each conversation to the flow collector, which keeps 7 days of history on a 10Gi volume and answers the console. Optional dashed arrows copy the records from the collector to IBM Cloud Logs, and to Splunk, IBM QRadar or an IPFIX collector that you run.](../../images/11-flow-monitoring.drawio.svg)

[Download the editable diagram](../../images/11-flow-monitoring.drawio.svg). Grey labels exist before this tutorial and bold labels are created in it. The numbers in the picture are:

1. The flow agent on every worker (step 2).
2. The flow collector and its store volume (step 2).
3. The optional copy to IBM Cloud Logs (step 5).
4. The optional copy to Splunk, IBM QRadar or an IPFIX collector (step 6).

## Before you begin

- The operator is installed from its Helm chart in the folder `deploy/helm/rovs-vpc-cni-lite`, in the namespace `rovs-vpc-cni-lite`, and you have the values file `values-<cluster>.yaml` from your last upgrade. [Prepare a ROVS cluster for the VPC CNI operator](00-prerequisites.md) covers the account and cluster settings that the operator needs.
- You have VMs on a network that the operator manages. Flow monitoring records the traffic of those VMs.
- `CTX` holds the name of the `kubectl` context of the cluster. Every `oc` and `helm` command here names it, so a command never runs against another cluster.
- **Red Hat does not support the agent.** The agent is open-source software that watches network traffic inside the kernel. This operator's chart ships it outside Red Hat's product, so a Red Hat support case about the agent is not accepted. Fixes and upgrades come with this operator's releases.
- **The agent runs as a privileged program on every worker.** The chart gives it its own security context constraint for that.
- **The agent counts every packet.** It does not sample. In a throughput test with the agent on and off, the agent lowered throughput by 0.26 % (one TCP stream), 2.58 % (32 TCP streams) and 2.13 % (disk copy), and UDP was not slower. Measure the cost on your own workers before you rely on these figures.
- **The collector uses a volume.** It keeps seven days of history. The default is 10 Gi on the default storage class, and it bills like any volume. With four busy test VMs on three workers, each worker sent 1.2 to 2.6 records a minute and the store grew by about 13.5 KB a day. Your volume of records depends on how many different conversations your VMs have.

## Terms used in this tutorial

- **Flow:** the traffic between one client and one server port, counted in bytes, packets and connections. A flow holds no packet contents.
- **Flow agent:** a program that runs on every worker as a DaemonSet (a pod that Kubernetes starts on each node). It attaches to the kernel's network path, counts the packets of VMs and sends one record a minute for each conversation.
- **Flow collector:** one pod that receives the agents' records, keeps seven days of them on a volume and answers the console's queries.
- **Internal range:** an address range that lies inside the cluster. A flow whose two ends are both in the list of internal ranges is dropped in the kernel and never counted.
- **CIDR:** a range written as an address and a prefix length, for example `172.23.0.0/17`.
- **Security context constraint:** an OpenShift object that says which privileges a pod may have.
- **BFF:** the service behind the operator's console. It reads the flow collector for the console's pages.
- **IBM Cloud Logs:** the IBM Cloud service that stores and searches logs. It bills for each GB it receives.
- **HEC:** the HTTP Event Collector, Splunk's HTTP interface for events.
- **LEEF:** the Log Event Extended Format that IBM QRadar reads. LEEF 2.0 lines travel over syslog.
- **IPFIX:** the IP Flow Information Export protocol (RFC 7011), a standard format for flow records.

## Step 1: Read the cluster's internal ranges

Traffic between two addresses that are both inside the cluster is of no use here, so the agent drops it in the kernel. You tell the agent which ranges are inside with `flowMonitoring.internalRanges`. Give at most 14 ranges, as CIDRs. The commands read the pod and service networks, the workers' own addresses and the OVN internal ranges from the cluster.

```bash
# pod network and service network
oc --context "$CTX" get network.config.openshift.io cluster \
  -o jsonpath='{.spec.clusterNetwork[*].cidr}{"\n"}{.spec.serviceNetwork[*]}{"\n"}'

# the workers' own addresses (use the range that holds them)
oc --context "$CTX" get nodes -o jsonpath='{range .items[*]}{.metadata.annotations.k8s\.ovn\.org/node-primary-ifaddr}{"\n"}{end}'

# the OVN internal ranges: join, transit and masquerade
oc --context "$CTX" get network.operator.openshift.io cluster -o yaml | grep -iE 'internalJoinSubnet|internalTransitSwitchSubnet|internalMasqueradeSubnet'
```

If the last command prints nothing for a range, OVN uses its default. On current ROVS clusters the defaults are `100.64.0.0/16` (join), `100.88.0.0/16` (transit) and `169.254.64.0/18` (masquerade). The `k8s.ovn.org/node-transit-switch-port-ifaddr` annotation on a node confirms the transit range.

Leave the network of your VMs out of the list. A flow is dropped only when both ends are in the list, so a VM's traffic to the internet or to another VM stays in only if the VM's network is not listed. Leave out the VPC subnets that your VM networks use and any other range you want to see.

If you leave the list empty, every flow is kept. That works, but the store grows much faster.

## Step 2: Switch flow monitoring on

Add the switch and the ranges to the values file, then run the Helm upgrade. `enabled` turns the feature on. `internalRanges` is the list from step 1. `collector.storage` is the size of the volume for the 7-day store.

```yaml
flowMonitoring:
  enabled: true
  internalRanges:
    - 172.23.0.0/17
    - 172.26.0.0/16
    # ...the rest of your list
  collector:
    storage: 10Gi
```

Run the upgrade with the context pinned and the same values file as your last upgrade.

```bash
helm --kube-context "$CTX" -n rovs-vpc-cni-lite upgrade rovs-vpc-cni-lite \
  deploy/helm/rovs-vpc-cni-lite -f deploy/helm/rovs-vpc-cni-lite/values-<cluster>.yaml
```

`<cluster>` is the name in your values file. The chart adds an agent on every worker, one collector with its volume, a NetworkPolicy for the collector, and a Secret that the BFF and the collector share.

## Step 3: Check that the agents and the collector run

List the DaemonSet, the Deployments and the volume claim of the release.

```bash
oc --context "$CTX" -n rovs-vpc-cni-lite get ds,deploy,pvc -l app.kubernetes.io/instance=rovs-vpc-cni-lite
```

Every agent pod must be Ready. Check the `READY` column. A new VM network needs no change here, and the agents do not restart when you add one. The first rows show in the console about a minute after the first traffic.

<!-- ev: flow-agents-ready -->

## Step 4: Read the flows in the console

Open a VM's page in the console (Networking, then the VM's detail) and the **Observe** page. They show these views:

- **Traffic**, on a VM's page, lists the conversations of that VM: the other side, the port, the direction, and bytes and packets each way. Choose the live view (the last five minutes) or a range of up to seven days.
- **Top talkers**, on Observe, lists the busiest conversations in the whole cluster in the window you choose. The side that offers the service (owns the port) is under **To**. ICMP has no such side, so its two ends are shown as End A and End B.
- **Connections (summed per minute)** counts the client ports seen in each minute and adds the minutes up. A connection that stays open for ten minutes counts ten times.
- **Firewall rule**, in a VM's Traffic table, names the distributed firewall rule that decides each conversation: "Allowed by app/web-to-db", "Denied by default deny", "Not enforced: app/block-8081" (or "Not enforced: default deny"), or a dash when no firewall policy governs the VM. "Not enforced" means the rule is `NotEnforceable`, for example because multi-network policy is off, so it denied nothing. The console works the rule out when you look, from the policies as they are now. It is not what OVN did at the time, so a policy edited since the traffic ran can show a different rule. You see the column only if your account can read the firewall policies.
- **Times** are in your browser's time zone. The zone name is on the screen.

Each row is named after the VM at the time it was written. If you rename or delete a VM later, old rows keep the old name.

### What the console says when data is missing

A quiet screen is not proof of quiet traffic. The console tells you when it may be missing something. If the collector cannot be reached, the screens say so. They do not show zero.

| Message | When it appears |
|---|---|
| "Some traffic is missing" | A worker's agent was not running or sent nothing. The message names the worker, the time and a reason: "the recorder was not running", "no recorder on this worker", "the recorder sent nothing" or "the flow collector was not running" (it restarted). |
| "This VM reports no address on network ..." | Neither the guest nor the VM's VPCVirtualMachine gives an address on that network, so its traffic there cannot be shown. |
| "The recorder on ... could not keep up and missed some connections" | A worker's agent had more new connections than it can hold between two sends. |
| "Flow history could not be saved completely" | The collector could not write to its volume. |
| "History starts at ..." | You asked for a window that begins before the store has any rows. |
| "Some records from ... were damaged and are missing" | The collector crashed during a write and repaired the file. |

## Step 5: Send a copy to IBM Cloud Logs (optional)

The console works without any IBM Cloud service. Cloud Logs adds the per-minute rows to a service that keeps a longer history and supports your own alerts. Cloud Logs bills for each GB it receives. Set up the instance and the key first.

1. Create an IBM Cloud Logs instance. Take its **ingestion endpoint**, which looks like `https://<instance>.ingress.<region>.logs.cloud.ibm.com`.
2. Create an API key that may send logs to the instance.
3. Put the key in a Secret in the release namespace. The key name must be `apikey`.

   ```bash
   oc --context "$CTX" -n rovs-vpc-cni-lite create secret generic flow-cloud-logs \
     --from-literal=apikey="$CLOUD_LOGS_API_KEY"
   ```

   `CLOUD_LOGS_API_KEY` holds the key from step 2.

4. Add the switch to the values file and run the upgrade from step 2 again.

   ```yaml
   flowMonitoring:
     cloudLogs:
       enabled: true
       endpoint: https://<instance>.ingress.<region>.logs.cloud.ibm.com
       apiKeySecret: flow-cloud-logs
   ```

The chart refuses to render if the switch is on and the endpoint or the Secret name is empty. The console shows the expected volume next to the Cloud Logs line, for example "about 450 MB a day" or "about 1.2 GB a day". It is the uncompressed size of the rows written in the last 24 hours, as Cloud Logs receives them, so it is close to what you are billed for. Read it before you leave the copy on. In a test, Cloud Logs received 38 per-minute rows for four test VMs.

<!-- ev: cloud-logs -->

## Step 6: Send a copy to Splunk, QRadar or an IPFIX collector (optional)

Each target is its own switch, and all are off by default. You can use more than one. Each has its own queue, so a slow target does not hold up the others. A target that is down gets the rows again when it is back. Up to 60 minutes of batches wait; after that the oldest are dropped and counted. Delivery is at least once, so a collector may see a row twice after a failure part-way through a batch. The console's flow status lists each target with its last send, last error, queued count and dropped count.

The rows carry VM names, namespaces and addresses. Send them only to a collector you trust.

**Splunk (HEC).** Create a HEC token, then put it in a Secret under the key `token`.

```bash
oc --context "$CTX" -n rovs-vpc-cni-lite create secret generic flow-splunk \
  --from-literal=token="$SPLUNK_HEC_TOKEN"
```

Add the target to the values file. `url` must be `https`. `index` is optional, and the token must be allowed to write to it. `sourceType` is the Splunk source type of each event.

```yaml
flowMonitoring:
  export:
    splunk:
      enabled: true
      url: https://splunk.example.com:8088
      tokenSecret: flow-splunk
      index: net
      sourceType: rovs:flow
```

Each row is posted as one event to `/services/collector/event`, with the token in the `Authorization: Splunk <token>` header. The `time` is the row's minute.

**IBM QRadar (LEEF 2.0 over syslog).** Add a log source for the collector in QRadar, then add the target. `host` is the syslog hostname, and QRadar routes events by it. `protocol` is `tcp`, `udp` or `tls`.

```yaml
flowMonitoring:
  export:
    host: rovs-prod
    qradar:
      enabled: true
      address: qradar.example.com:514
      protocol: tcp
```

Each row is one line: an RFC 5424 syslog header, then `LEEF:2.0|IBM|rovs-vpc-cni-lite|1.0|flow|^|` and `key=value` pairs separated by `^`. `src`, `dst` and `dstPort` are the client, the server and the service port. The others are custom properties: `protocol`, `vmNamespace`, `vmName`, `network`, `initiator`, `bytesOut`, `bytesIn`, `packetsOut`, `packetsIn`, `conns`, `node`, `minute`, `firewallRule` and `firewallAllowed`. Add them in QRadar to search on them.

**IPFIX (RFC 7011).** Add the target. `enterprise` is your private enterprise number.

```yaml
flowMonitoring:
  export:
    ipfix:
      enabled: true
      address: ipfix.example.com:4739
      protocol: tcp
      enterprise: 32473
```

Each row becomes two flow records, one for each direction. They carry the IANA elements flowStartMilliseconds, flowEndMilliseconds, the source and destination address (IPv4 or IPv6), the two transport ports, protocolIdentifier, octetDeltaCount and packetDeltaCount. The service port is the destination port of the record from the client and the source port of the reply. The client's own port is not kept, so it is 0. Over UDP the template is sent in every message and messages stay under 1400 bytes. Over TCP or TLS it is sent once per connection.

IANA has no element for a firewall rule, so three enterprise elements carry it under your enterprise number: 1 is the rule name (string), 2 is the verdict (0 deny, 1 allow, 255 no policy or not exported) and 3 is the VM as `namespace/name` (string). The default, 32473, is the number that RFC 5612 reserves for documentation. Set your own registered number, and give your collector a template for these elements, before you rely on them.

**TLS.** For `protocol: tls` and for Splunk, put the CA that signs the target's certificate in a Secret under the key `ca.crt` and name it. Without it the system's CA roots are used.

```yaml
flowMonitoring:
  export:
    caSecret: flow-export-ca
```

**The firewall rule.** Set `flowMonitoring.export.firewallRule: true` to add the rule that decides each row to what you send. The collector then reads the firewall policies, groups, VMs, their launcher pods and the networks once a minute. It reads them only, the same objects the console's firewall page reads. It names the rule as the console's VM Traffic table does: "policy/rule" or "default deny". A rule that is not enforced is named "policy/rule (not enforced)" and carries no verdict. A default deny that is not enforced is named "default deny (not enforced)", which is the case on a LocalNet network while multi-network policy is off. The name comes from the policies as they are now, not as they were when the flow ran. A row that no policy governs has no rule. The chart refuses to render with `firewallRule` on and no target on.

Run the upgrade from step 2 again after you add a target.

## Step 7: Switch flow monitoring off and remove the volume

Set `flowMonitoring.enabled` to `false` in the values file and run the upgrade from step 2 again. The agents go, and with them their attachments on the workers.

The store volume stays, and it keeps billing. The chart keeps it on purpose, so switching back on shows the old history again. It also stays after `helm uninstall`. Delete it when you are sure you do not want the history.

```bash
oc --context "$CTX" -n rovs-vpc-cni-lite delete pvc -l app.kubernetes.io/component=flow-collector
```

## How flow monitoring behaves

- **Rotating the shared token.** The BFF and the collector share a random token in the Secret `<release>-flow-api-token` (`rovs-vpc-cni-lite-flow-api-token` for the release name used here). The chart makes it once and keeps it across upgrades. If you replace it, restart both the BFF and the collector with `oc rollout restart` on each Deployment. Until you do, the console shows "the flow collector refused the console's credentials".
- **The store is capped.** It uses at most nine tenths of its volume. When it is full, the oldest hour goes first. Grow the volume only on a storage class that allows it.
- **Each site is separate.** Each cluster keeps the history of its own VMs. After a failover, the history at the second site starts from when the VM started there.
- **The firewall rule is not stored.** The console works it out from the policies as they are now. Rows sent to Cloud Logs do not carry it. The Splunk, QRadar and IPFIX targets can (`export.firewallRule`).
- **No other collectors.** The records go to the console and, if you set them, to Cloud Logs, Splunk, QRadar or an IPFIX collector. Nothing else is built.

## Where these come from

- `test/e2e/rovs/flows.sh` and `flowlog-gate.sh`: the live test of the agents, the collector and the console flows.
- `deploy/helm/rovs-vpc-cni-lite`: the chart values that switch flow monitoring on.

## Next steps

- Remove the Cloud Logs Secret, the Splunk Secret and the CA Secret if you no longer send copies, and delete the store volume as in step 7.
- [Capture VM packet headers with the ROVS VPC CNI console](14-traffic-capture.md) records packet headers of one VM when flow records are not enough.
- [Control VM traffic with the ROVS VPC CNI firewall](11-firewall.md) explains the distributed firewall rules that the Firewall rule column names.
