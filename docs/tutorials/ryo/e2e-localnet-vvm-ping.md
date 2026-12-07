# Give a VM a floating IP on a LocalNet with ROVS VPC CNI

Create a VM on a LocalNet with a VPC network interface and floating IP, then test outbound ping, inbound TCP 443, a security group and a policy.

This tutorial is for clusters you own, in `clusterMode: unmanaged` (RYO). Do not follow it on a managed ROVS cluster. [Prepare a ROVS cluster for the VPC CNI operator](../rovs/00-prerequisites.md) lists the differences.

By the end of this tutorial you will have:

- a security group attached to exactly one network interface, with one inbound rule for TCP 443;
- a LocalNet network that the operator turned into a VPC subnet, a VLAN attachment and a bridge configuration;
- a VM whose interface, reserved IP and floating IP the operator created in the VPC;
- a passing outbound ping to `1.1.1.1` and a passing inbound request to the floating IP on port 443;
- a `MultiNetworkPolicy` that blocks one client on the segment while the internet path keeps working.

You author a `ClusterUserDefinedNetwork` and a `VPCVirtualMachine`, plus one `ibmcloud` command for the security group. The operator's reconcilers create every other VPC resource.

![Diagram: The internet reaches a VM on a LocalNet subnet in a VPC through a floating IP, which the VPC translates to the reserved IP 10.50.50.5 of the virtual network interface. The security group e2e-t1-vm-sg guards the interface and allows TCP 443. Outbound traffic from the VM leaves through the public gateway on the subnet.](../../images/e2e-localnet-vvm-ping.drawio.svg)

[Download the diagram](../../images/e2e-localnet-vvm-ping.drawio.svg) to open and edit it in draw.io. Grey labels existed before this tutorial. Bold labels are created here.

1. The security group `e2e-t1-vm-sg` (step 1).
2. The LocalNet network, with its VPC subnet and VLAN 301 attachment (step 2).
3. The virtual network interface and its reserved IP (step 3).
4. The floating IP on that interface (step 3).
5. The VM `e2e-t1-vm` (step 3).
6. The outbound and inbound tests (steps 5 and 6).

## Before you begin

- The operator, the console back end (BFF) and the console plugin are deployed from `main` with `nncp.enabled: true`, and the trunk NIC is set in `nncp.secondaryNIC`.
- `useMultiNetworkPolicy: true` is set on the cluster network operator. In the console, **Security**, then **OVN Policies**, has an **Enable** button.
- A `fedora` golden-image `DataSource` exists in the namespace `openshift-virtualization-os-images`.
- `virtctl` is on your path, and the `ibmcloud` CLI targets the region of the VPC.
- You pass the kube context on every command. This tutorial writes it as `--context <context>`.
- You have these values. The steps use them as placeholders.

| Placeholder | What it is |
|---|---|
| `<vpc-id>` | ID of the VPC |
| `<zone>` | Zone of the subnet, for example `eu-de-1` |
| `<resource-group-id>` | ID of the resource group |
| CIDR `10.50.50.0/24` | A free CIDR inside an existing address prefix. Check with `ibmcloud is vpc-address-prefixes`. If none is free, create a prefix with `ibmcloud is vpc-address-prefix-create` |
| VLAN ID `301` | A free VLAN ID that the trunk allows. Check with `ibmcloud is subnets --vpc <vpc-id>` |
| `<acl-id>` | ID of the network ACL for the subnet |
| `<public-gateway-id>` | ID of the public gateway for outbound traffic. It is the operator-level default |

## Terms used in this tutorial

- **RYO (unmanaged):** a cluster whose VPC account and bare metal servers are yours. The operator calls the VPC API directly for the whole resource lifecycle.
- **LocalNet:** an OVN network type that bridges the cluster's overlay to a physical VLAN. Here it carries VLAN 301 to the VPC subnet.
- **CUDN:** `ClusterUserDefinedNetwork`, the OVN-Kubernetes resource that defines a network for the namespaces it selects.
- **VLAN attachment:** the VPC resource that attaches a VLAN of a bare metal server's trunk NIC to a subnet.
- **NNCP:** `NodeNetworkConfigurationPolicy`, the resource that configures a node's network. The operator creates one to put the trunk NIC into the bridge `br-localnet`.
- **VNI:** virtual network interface, the VPC object that holds a MAC address and an IP for a VM.
- **Reserved IP (RIP):** an address in the subnet that the VPC keeps for one interface.
- **Floating IP (FIP):** a public address that the VPC maps to the interface.
- **Infrastructure NAT:** the VPC fabric translates between the floating IP and the private IP. With `enable_infrastructure_nat: true` the guest only sees its private reserved IP.
- **Security group (SG):** stateful VPC rules for the interfaces it is attached to.
- **`VPCVirtualMachine`:** the operator's resource that creates the VNI, the floating IP and a generated KubeVirt VM. It is the only VM creation path.
- **`MultiNetworkPolicy`:** a network policy for a secondary network. It is enforced on the segment independently of the security group.

## Step 1: Create a security group for one interface

Create a security group that you attach only to this VM's interface, never the VPC default security group and never a shared one. It allows TCP 443 in from anywhere and everything out. Security groups are stateful, so ping replies follow the outbound connection entry.

```bash
ibmcloud is security-group-create e2e-t1-vm-sg <vpc-id> --resource-group-id <resource-group-id>
ibmcloud is security-group-rule-add e2e-t1-vm-sg inbound tcp --port-min 443 --port-max 443 --remote 0.0.0.0/0
ibmcloud is security-group-rule-add e2e-t1-vm-sg outbound all --remote 0.0.0.0/0
```

The first command prints the ID of the group. Keep it as `<sg-id>`.

## Step 2: Create the namespace and the LocalNet CUDN

The CUDN reconciler provisions the VPC subnet, the VLAN attachment and the NNCP from four annotations. It needs all four: `cidr`, `vlan-id`, `security-group-ids` and `acl-id`. It does not take the VLAN from `spec.network.localnet.vlan.access.id`, which drives the OVN side only. It reports a missing annotation one error at a time. The console wizard sets all four, so a hand-written CUDN is where this fails. The zone and the VPC ID come from operator-level configuration. A per-CUDN annotation `vpc.rovs.ibm.com/public-gateway-id` overrides the default public gateway.

```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: e2e-t1
---
apiVersion: k8s.ovn.org/v1
kind: ClusterUserDefinedNetwork
metadata:
  name: e2e-t1-localnet
  annotations:
    vpc.rovs.ibm.com/cidr: 10.50.50.0/24
    vpc.rovs.ibm.com/vlan-id: "301"
    vpc.rovs.ibm.com/security-group-ids: <sg-id>
    vpc.rovs.ibm.com/acl-id: <acl-id>
spec:
  namespaceSelector:
    matchExpressions:
      - key: kubernetes.io/metadata.name
        operator: In
        values: [e2e-t1]
  network:
    topology: Localnet
    localnet:
      role: Secondary
      ipam:
        mode: Disabled           # the guest IP comes from injected cloud-init
      physicalNetworkName: e2e-t1-localnet
      vlan:
        mode: Access
        access:
          id: 301
```

`physicalNetworkName` becomes the OVN bridge-mapping network name and the NNCP suffix `localnet-<name>`. Keep it unique for each LocalNet. `ipam.mode: Disabled` leaves addressing to the cloud-init data that step 3 injects.

Save the manifest as `e2e-t1-localnet.yaml` and apply it. Then read the annotations that the reconciler writes back.

```bash
oc --context <context> apply -f e2e-t1-localnet.yaml
oc --context <context> get clusteruserdefinednetwork e2e-t1-localnet \
  -o jsonpath='{.metadata.annotations}' | python3 -m json.tool | grep vpc.rovs
oc --context <context> wait --for=condition=Available nncp/localnet-e2e-t1-localnet --timeout=120s
```

The annotations appeared after about one minute. The output includes these lines, with IDs shortened:

```text
  "vpc.rovs.ibm.com/subnet-id": "<id>",
  "vpc.rovs.ibm.com/subnet-status": "available",
  "vpc.rovs.ibm.com/vlan-attachments": "<node>:<id>",
  "vpc.rovs.ibm.com/nncp-name": "localnet-e2e-t1-localnet",
```

## Step 3: Create the VPCVirtualMachine

The `VPCVirtualMachine` controller creates the VNI and a floating IP, then generates the KubeVirt VM with the VNI's MAC and a cloud-init `networkData` that matches the MAC: the address and a default route through the subnet's `.1`. The VPC reserves the IP when `ipConfig` is empty. The template is an ordinary VM spec without `interfaces` or `networks`, which the controller injects. The `cloudInitNoCloud` volume must be present, because the controller writes the network configuration into its `networkData`. Without it the guest gets no address. `runcmd` starts a listener on port 443 for the inbound test.

```yaml
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCVirtualMachine
metadata:
  name: e2e-t1-vm
  namespace: e2e-t1
spec:
  networks:
    - name: vpcnet
      cudnRef: e2e-t1-localnet
      floatingIP: true
      securityGroups:
        - <sg-id>
  virtualMachineTemplate:
    dataVolumeTemplates:
      - metadata:
          name: e2e-t1-vm-volume
        spec:
          sourceRef:
            kind: DataSource
            name: fedora
            namespace: openshift-virtualization-os-images
          storage:
            resources:
              requests:
                storage: 30Gi
    runStrategy: Always
    template:
      spec:
        architecture: amd64
        domain:
          cpu:
            cores: 1
          devices:
            disks:
              - disk: {bus: virtio}
                name: disk0
              - disk: {bus: virtio}
                name: cloudinitdisk
          resources:
            requests:
              memory: 2Gi
        networks: []
        volumes:
          - dataVolume:
              name: e2e-t1-vm-volume
            name: disk0
          - cloudInitNoCloud:
              userData: |-
                #cloud-config
                user: fedora
                password: fedora
                chpasswd:
                  expire: false
                ssh_pwauth: true
                write_files:
                  - path: /srv/e2e/index.html
                    content: |
                      e2e-t1-localnet-vvm OK
                runcmd:
                  - [sh, -c, "cd /srv/e2e && nohup python3 -m http.server 443 >/var/log/e2e-http.log 2>&1 &"]
            name: cloudinitdisk
```

Save the manifest as `e2e-t1-vm.yaml`, apply it and read the status.

```bash
oc --context <context> apply -f e2e-t1-vm.yaml
oc --context <context> get vvm e2e-t1-vm -n e2e-t1 -o jsonpath='{.status.phase} {.status.networks}'
oc --context <context> get vni,fip -n e2e-t1
oc --context <context> wait --for=condition=Ready vmi/e2e-t1-vm -n e2e-t1 --timeout=600s
```

The VPC side was `Ready` after about one minute. The guest boot took 2 to 5 minutes, because the DataVolume clones the image. The status line has this shape:

```text
Ready [{"fipAddress":"<FIP>","ip":"10.50.50.5","mac":"02:00:02:CC:12:BC",
        "name":"vpcnet","vniName":"e2e-t1-vm-vpcnet"}]
```

## Step 4: Check that the security group covers one interface

Read the VNI and the security group from the VPC. The VNI carries only the dedicated group, and the group targets only this VNI.

```bash
ibmcloud is virtual-network-interface <vni-id> --output json
ibmcloud is security-group e2e-t1-vm-sg --output json
```

The VNI output lists the security group `e2e-t1-vm-sg` and shows `enable_infrastructure_nat: true`. The security group output lists the target `e2e-t1-vm-vpcnet`.

The `VPCVirtualMachine` path creates VNIs with infrastructure NAT on, so the fabric performs floating IP NAT in both directions. The guest sees only its private reserved IP, with no floating IP configuration inside the VM and no DNAT. A gateway's uplink interface behaves differently. [Publish a VM on a public address with ROVS VPC CNI](e2e-t3-l2-gateway-par.md) covers it.

## Step 5: Test outbound traffic with ping

Open the VM console and ping a public address. The subnet's public gateway carries the traffic out.

```bash
virtctl --kubeconfig <pinned-kubeconfig> console e2e-t1-vm -n e2e-t1
```

Sign in as `fedora` with the password `fedora`, then run:

```bash
ping -c4 -W3 1.1.1.1
```

```text
64 bytes from 1.1.1.1: icmp_seq=1 ttl=57 time=5.08 ms
--- 1.1.1.1 ping statistics ---
4 packets transmitted, 4 received, 0% packet loss, time 3005ms
```

For an unattended run, this `expect` script does the same. Match ` 0% packet loss` with a leading space and test `100%` first, because a bare `0% packet loss` also matches inside `100% packet loss`.

```bash
expect <<'EOF'
set timeout 240
spawn virtctl console e2e-t1-vm -n e2e-t1
send "\r"
expect { "login:" { send "fedora\r" } timeout { exit 2 } }
expect "Password:"; send "fedora\r"
expect -re {\$ }
send "ping -c 4 1.1.1.1\r"
expect { "100% packet loss" { puts "\n\nPING FAIL"; exit 1 }
         -re " 0% packet loss" { puts "\n\nPING OK"; exit 0 }
         timeout { exit 3 } }
EOF
```

## Step 6: Test inbound traffic and the security group

From a workstation on the public internet, not the cluster, request port 443 on the floating IP. Then request port 22. The guest listens on port 22, but the security group has no rule for it, so the fabric drops the SYN. The connection times out instead of being refused.

```bash
curl --connect-timeout 10 http://<FIP>:443/
curl -s --connect-timeout 8 http://<FIP>:22/ ; echo rc=$?
```

```text
e2e-t1-localnet-vvm OK
rc=28
```

The first request returns the marker page. The second ends with `rc=28`, a timeout caused by the security group.

## Step 7: Enforce a MultiNetworkPolicy

To show that the policy works independently of the security group, use a client pod on the segment. The security group allows port 443 from anywhere, so any block on port 443 comes from the policy. The `ips` request binds OVN port security to that address. That is fine for a client. Never do it for a router or forwarding pod.

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: e2e-t1-client
  namespace: e2e-t1
  annotations:
    k8s.v1.cni.cncf.io/networks: '[{"name":"e2e-t1-localnet","namespace":"e2e-t1","ips":["10.50.50.99/24"]}]'
spec:
  containers:
    - name: client
      image: registry.access.redhat.com/ubi9/ubi:latest
      command: ["sleep", "infinity"]
```

Save it as `e2e-t1-client.yaml`, apply it, and check the baseline with no policy.

```bash
oc --context <context> apply -f e2e-t1-client.yaml
oc --context <context> exec e2e-t1-client -n e2e-t1 -- curl -s http://10.50.50.5:443/
```

The baseline prints `e2e-t1-localnet-vvm OK`. Now apply a policy that allows port 443 from everywhere except the client.

```yaml
apiVersion: k8s.cni.cncf.io/v1beta1
kind: MultiNetworkPolicy
metadata:
  name: e2e-t1-allow-443-except-client
  namespace: e2e-t1
  annotations:
    k8s.v1.cni.cncf.io/policy-for: e2e-t1/e2e-t1-localnet
spec:
  podSelector: {}
  policyTypes:
    - Ingress
  ingress:
    - from:
        - ipBlock:
            cidr: 0.0.0.0/0
            except:
              - 10.50.50.99/32
      ports:
        - protocol: TCP
          port: 443
```

Save it as `e2e-t1-mnp.yaml`, apply it, and run both checks.

```bash
oc --context <context> apply -f e2e-t1-mnp.yaml
oc --context <context> exec e2e-t1-client -n e2e-t1 -- curl -s --connect-timeout 8 http://10.50.50.5:443/ ; echo rc=$?
curl -s http://<FIP>:443/
```

```text
rc=28
e2e-t1-localnet-vvm OK
```

The client's request times out, which the policy caused. The request from the internet still returns the marker page.

## If a step fails

| Symptom | Likely cause | Fix |
|---|---|---|
| The CUDN never gets `subnet-id` and the operator logs "missing required annotation" | One of the four required annotations is absent | Add `cidr`, `vlan-id`, `security-group-ids` and `acl-id`. The operator reports them one at a time |
| The CUDN never gets `subnet-id` and the annotations are present | The VPC API is unreachable, the CIDR conflicts, or no address prefix covers it | Read the operator logs, run `ibmcloud is subnets`, and make sure an address prefix covers the CIDR |
| `nncp/localnet-...` is `Degraded` | The trunk NIC is wrong or down | Check `NNCP_SECONDARY_NIC` in the operator ConfigMap |
| The VMI stays in `Provisioning` | The DataVolume clone is slow or failed | Run `oc describe dv -n e2e-t1` and check the storage class and CDI |
| The guest has no IP | The `cloudInitNoCloud` volume is missing, or the CUDN `ipam` is not `Disabled` | Add the cloud-init volume, and check the CUDN |
| The guest has an IP but `ping 10.50.50.1` fails | `br-localnet` has no physical uplink | Check that the NNCP put the trunk NIC into `br-localnet` |
| `ping 10.50.50.1` works but `1.1.1.1` fails | The subnet has no public gateway | Set `VPC_PUBLIC_GATEWAY_ID` in the operator, or the per-CUDN `public-gateway-id` annotation |
| `curl <FIP>:443` times out | The security group rule is missing or the listener did not start | Check the rules. In the guest run `ss -tlnp \| grep 443` and `cat /var/log/e2e-http.log` |
| `ibmcloud is ...` says `not_found` for resources that exist | The CLI targets the wrong region. The target region is a shared file that another session can change | Run `ibmcloud target -r <region>` first |

Table 1. Symptoms, causes and fixes for this tutorial.

## Next steps

Delete the resources in reverse order. Deletion cascades through owner references and finalizers.

```bash
oc --context <context> delete multi-networkpolicy e2e-t1-allow-443-except-client -n e2e-t1
oc --context <context> delete pod e2e-t1-client -n e2e-t1
oc --context <context> delete vpcvirtualmachine e2e-t1-vm -n e2e-t1
oc --context <context> delete clusteruserdefinednetwork e2e-t1-localnet
oc --context <context> delete namespace e2e-t1
ibmcloud is security-group-delete e2e-t1-vm-sg -f
```

Deleting the VM removes the generated VM, the VNI, the attachment and the floating IP. Deleting the CUDN removes the subnet, the NNCP and the VLAN attachment. Delete the security group after the VNI is gone. Check that nothing is left.

```bash
ibmcloud is subnets --vpc <vpc-id> | grep e2e-t1 || echo "subnet gone"
ibmcloud is virtual-network-interfaces | grep e2e-t1 || echo "VNIs gone"
```

- [Isolate two VMs on a Layer2 network with ROVS VPC CNI](e2e-t2-l2-east-west.md) puts two VMs on a segment with no VPC resources.
- [Delete a VM and its VPC resources with ROVS VPC CNI](e2e-teardown.md) explains the delete order and its failure cases.

## Where these come from

- IBM Cloud, virtual network interfaces: [https://cloud.ibm.com/docs/vpc?topic=vpc-vni-about](https://cloud.ibm.com/docs/vpc?topic=vpc-vni-about)
- IBM Cloud, networking for VPC (floating IPs): [https://cloud.ibm.com/docs/vpc?topic=vpc-about-networking-for-vpc](https://cloud.ibm.com/docs/vpc?topic=vpc-about-networking-for-vpc)
- IBM Cloud, security groups: [https://cloud.ibm.com/docs/vpc?topic=vpc-using-security-groups](https://cloud.ibm.com/docs/vpc?topic=vpc-using-security-groups)
