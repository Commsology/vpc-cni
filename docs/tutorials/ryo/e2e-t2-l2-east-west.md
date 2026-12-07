# Isolate two VMs on a Layer2 network with ROVS VPC CNI

Put two VPCVirtualMachines on one Layer2 network with no VPC resources, test traffic between them, and limit it to TCP 443 with a MultiNetworkPolicy.

This tutorial is for clusters you own, in `clusterMode: unmanaged` (RYO). Do not follow it on a managed ROVS cluster. [Prepare a ROVS cluster for the VPC CNI operator](../rovs/00-prerequisites.md) lists the differences.

By the end of this tutorial you will have:

- a Layer2 network with no `vpc.rovs.ibm.com` annotations and no VPC subnet, interface or VLAN attachment;
- two VMs with static addresses and generated MAC addresses on that network;
- a baseline that shows ping and TCP 443 working between the VMs;
- a policy that leaves TCP 443 working and blocks ping.

The tutorial is the control case: it shows that overlay isolation and `MultiNetworkPolicy` enforcement work without any VPC involvement.

![Diagram: Two VMs, e2e-t2-vm-a at 10.224.0.10 and e2e-t2-vm-b at 10.224.0.11, sit on the Layer2 network e2e-t2-l2 in the namespace e2e-t2. The policy e2e-t2-allow-443-only applies to both and lets TCP 443 pass from one VM to the other. Nothing is created in the VPC.](../../images/e2e-t2-l2-east-west.drawio.svg)

[Download the diagram](../../images/e2e-t2-l2-east-west.drawio.svg) to open and edit it in draw.io. Grey labels existed before this tutorial. Bold labels are created here.

1. The Layer2 network `e2e-t2-l2` (step 1).
2. The two VMs with static addresses (step 2).
3. The test between the VMs (steps 3 and 4).
4. The policy `e2e-t2-allow-443-only` (step 4).

## Before you begin

- The operator is deployed from `main`.
- `useMultiNetworkPolicy: true` is set on the cluster network operator. In the console, **Security**, then **OVN Policies**, has an **Enable** button.
- A `fedora` golden-image `DataSource` exists in the namespace `openshift-virtualization-os-images`.
- `virtctl` is on your path.
- You pass the kube context on every command. This tutorial writes it as `--context <context>`.

## Terms used in this tutorial

- **Layer2 network:** an OVN-Kubernetes overlay network that joins the VMs on one segment with no router and no VPC subnet.
- **CUDN:** `ClusterUserDefinedNetwork`, the OVN-Kubernetes resource that defines a network for the namespaces it selects.
- **`VPCVirtualMachine`:** the operator's resource that generates a KubeVirt VM. On a Layer2 network it creates no virtual network interface.
- **Static address:** an address that `ipConfig: static` sets with `address` and `prefixLength`. A `gateway` is optional and is left out on a segment with no router.
- **cloud-init `networkData`:** the network configuration that the controller writes, matched to the VM's MAC address, so the guest receives its address.
- **`MultiNetworkPolicy`:** a network policy for a secondary network.
- **VNI:** virtual network interface, the VPC object for a VM's address. This tutorial creates none.

## Step 1: Create the namespace and the Layer2 CUDN

A Layer2 CUDN needs none of the `vpc.rovs.ibm.com` annotations. A LocalNet CUDN needs four. `ipam.mode: Disabled` leaves the guest addresses to the static `ipConfig` of step 2.

```yaml
apiVersion: v1
kind: Namespace
metadata:
  name: e2e-t2
---
apiVersion: k8s.ovn.org/v1
kind: ClusterUserDefinedNetwork
metadata:
  name: e2e-t2-l2
spec:
  namespaceSelector:
    matchExpressions:
      - key: kubernetes.io/metadata.name
        operator: In
        values: [e2e-t2]
  network:
    topology: Layer2
    layer2:
      role: Secondary
      ipam:
        mode: Disabled
```

Save it as `e2e-t2-l2.yaml` and apply it.

```bash
oc --context <context> apply -f e2e-t2-l2.yaml
```

## Step 2: Create two VMs with static addresses

On a Layer2 network the controller creates no VNI. It generates a MAC address. `ipConfig: static` needs `address` and `prefixLength`. The address reaches the guest through the injected cloud-init `networkData`. Apply this manifest twice: `e2e-t2-vm-a` with `10.224.0.10`, and `e2e-t2-vm-b` with `10.224.0.11`. Change the name, the volume name, the address and the marker text each time.

```yaml
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCVirtualMachine
metadata:
  name: e2e-t2-vm-a
  namespace: e2e-t2
spec:
  networks:
    - name: l2net
      cudnRef: e2e-t2-l2
      ipConfig:
        mode: static
        address: 10.224.0.10
        prefixLength: 24
  virtualMachineTemplate:
    dataVolumeTemplates:
      - metadata:
          name: e2e-t2-vm-a-volume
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
              name: e2e-t2-vm-a-volume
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
                      e2e-t2 vm-a OK
                runcmd:
                  - [sh, -c, "cd /srv/e2e && nohup python3 -m http.server 443 >/var/log/e2e-http.log 2>&1 &"]
            name: cloudinitdisk
```

Save the two manifests as `e2e-t2-vm-a.yaml` and `e2e-t2-vm-b.yaml`, apply both, then read the status of the controller and check that no VNI exists.

```bash
oc --context <context> apply -f e2e-t2-vm-a.yaml -f e2e-t2-vm-b.yaml
oc --context <context> get vvm -n e2e-t2 -o jsonpath='{range .items[*]}{.metadata.name} {.status.phase} {.status.networks}{"\n"}{end}'
oc --context <context> get vni -n e2e-t2
```

```text
e2e-t2-vm-a Ready [{"attached":true,"ip":"10.224.0.10","mac":"02:40:1c:1c:a3:c8","name":"l2net"}]
e2e-t2-vm-b Ready [{"attached":true,"ip":"10.224.0.11","mac":"02:bb:8c:a5:d6:54","name":"l2net"}]
No resources found
```

Both VMs are `Ready` with generated MAC addresses. `No resources found` is correct, because a Layer2 network has no VPC backing.

## Step 3: Test traffic between the VMs with no policy

Open the console of `e2e-t2-vm-b` and sign in as `fedora` with the password `fedora`. Ping `e2e-t2-vm-a` and request its marker page.

```bash
virtctl console e2e-t2-vm-b -n e2e-t2
```

```bash
ping -c3 -W2 10.224.0.10 | tail -2
curl -s http://10.224.0.10:443/
```

```text
3 packets transmitted, 3 received, 0% packet loss, time 2028ms
e2e-t2 vm-a OK
```

Both tests pass: all three pings were answered and the marker page came back.

## Step 4: Allow only TCP 443 with a MultiNetworkPolicy

The policy admits ingress from the segment's own CIDR on TCP 443 only. ICMP is not in the policy, so ping stops while port 443 keeps working. The annotation `k8s.v1.cni.cncf.io/policy-for` ties the policy to the network.

```yaml
apiVersion: k8s.cni.cncf.io/v1beta1
kind: MultiNetworkPolicy
metadata:
  name: e2e-t2-allow-443-only
  namespace: e2e-t2
  annotations:
    k8s.v1.cni.cncf.io/policy-for: e2e-t2/e2e-t2-l2
spec:
  podSelector: {}
  policyTypes:
    - Ingress
  ingress:
    - from:
        - ipBlock:
            cidr: 10.224.0.0/24
      ports:
        - protocol: TCP
          port: 443
```

Save it as `e2e-t2-mnp.yaml` and apply it. Repeat the two tests from `e2e-t2-vm-b`.

```bash
oc --context <context> apply -f e2e-t2-mnp.yaml
```

```bash
ping -c3 -W2 10.224.0.10 | tail -2
curl -s http://10.224.0.10:443/
```

```text
3 packets transmitted, 0 received, 100% packet loss, time 2060ms
e2e-t2 vm-a OK
```

The ping gets no answer, and the marker page still comes back.

## Where these come from

- `pkg/controller/cudn/reconciler.go`: why a Layer2 network needs no VPC resources.
- `api/v1alpha1/vpcvirtualmachine_types.go`: the VM network fields used in step 2.

## Next steps

Delete the resources. No VPC resource was created, so nothing needs cleaning in the VPC.

```bash
oc --context <context> delete multi-networkpolicy e2e-t2-allow-443-only -n e2e-t2
oc --context <context> delete vpcvirtualmachine e2e-t2-vm-a e2e-t2-vm-b -n e2e-t2
oc --context <context> delete clusteruserdefinednetwork e2e-t2-l2
oc --context <context> delete namespace e2e-t2
```

- [Publish a VM on a public address with ROVS VPC CNI](e2e-t3-l2-gateway-par.md) puts a Layer2 VM behind a gateway with a public address range.
