# Capture VM packet headers with the ROVS VPC CNI console

Record the packet headers of one VM for up to one hour from the ROVS VPC CNI console, then download them as text. Administrators only, off by default.

By the end of this tutorial you will have:

- traffic capture switched on, with its admission policy and security context constraint (SCC) in the cluster;
- a capture of one VM's packet headers, started from the console and limited to 1 to 60 minutes;
- the capture downloaded as text, one line per packet;
- an audit line in the console's log for the start and for the download.

This tutorial does not cover flow monitoring, which records flows for the whole cluster. [Monitor VM network traffic with flow monitoring on ROVS](11-flow-monitoring.md) covers that.

![Diagram: The administrator starts a capture in the console. The console asks the cluster to add a tcpdump container to the virt-launcher pod of the VM, and the admission policy checks and allows the request. The container records the packets of the VM, and the console writes an audit line.](../../images/14-traffic-capture.drawio.svg)

[Download the diagram](../../images/14-traffic-capture.drawio.svg) to open and edit it in draw.io. Grey labels were there before this tutorial. Bold labels are created or used here.

1. The chart switches capture on: it adds the capture right, the pod rights, the admission policy and the SCC.
2. The administrator starts a capture on a VM in the console.
3. The console adds a container that runs `tcpdump` to the pod of the VM.
4. The console writes an audit line for each start and each download.

## Before you begin

- The operator and the console are installed with the Helm chart `deploy/helm/rovs-vpc-cni-lite`, as in [Prepare a ROVS cluster for the VPC CNI operator](00-prerequisites.md). The release is called `rovs-vpc-cni-lite` in these commands.
- At least one Networked VM is running. You know its name and namespace.
- You sign in to the console with a user that holds the console admin role.
- The router image includes `tcpdump`. The router image that the chart ships does.
- `<context>` is the kube context of the cluster.

## Terms used in this tutorial

- **Networked VM:** a VM that the operator manages, listed in the console under **Networked VMs**.
- **BFF:** the console's back-end service. It checks your rights, adds the capture container and reads its log, using its own service account.
- **virt-launcher pod:** the pod that runs one VM. Its name starts with `virt-launcher`.
- **Ephemeral container:** a container added to a pod that is already running. It cannot be removed until the pod restarts.
- **`tcpdump`:** a command that prints one line per packet that crosses an interface.
- **Admission policy:** a rule that the cluster API server applies to every request of a given kind, before it stores the object. Here the policy `<release>-capture` governs every new ephemeral container on a virt-launcher pod.
- **SCC (security context constraint):** an OpenShift rule that says which security settings a pod may use. OpenShift judges the whole virt-launcher pod, not only the new container.
- **`NET_RAW`:** the Linux capability that lets a process open a raw network socket. `tcpdump` needs it.
- **RBAC:** Kubernetes role-based access control. A right is a verb on a resource, such as `create` on `vpcnetworking/capture`.

## What a capture records and what it limits

A capture keeps only the first 128 bytes of each packet: addresses, ports and flags, never the data. It sees the pod network of the VM, so it shows the traffic on the VM's interfaces. A capture ends at its time or after 100,000 packets.

These limits always hold:

- One hour at most. The console refuses more, the container ends itself, and the admission policy refuses a capture container that asks for more.
- One capture at a time for each VM.
- Administrators only. The console asks the cluster whether you hold the capture right, `create` on `vpcnetworking/capture`. Only the console admin role carries it, and only when capture is switched on. The admin role holds no pod right: the console's own service account adds the container and reads its log, after that check.
- The policy lets only the console's service account add an ephemeral container to a virt-launcher pod, and only an exact capture container: the capture image, the fixed `tcpdump` command under a timeout of at most 3600 seconds, a filter made only of the allowed words, only the `NET_RAW` capability, no privilege, a read-only root, and no mounts or variables. Other people, including cluster administrators who run `kubectl debug`, cannot add a container to a virt-launcher pod while the policy is on.

## Step 1: Switch capture on

Capture is off by default. Set `capture.enabled` to `true` in the values file, or on the command line. `capture.image` names the image that holds `tcpdump`. An empty value means the router image.

```yaml
capture:
  enabled: true
  image: ""
```

```bash
helm upgrade rovs-vpc-cni-lite deploy/helm/rovs-vpc-cni-lite --reuse-values \
  --set capture.enabled=true --kube-context <context>
```

The upgrade adds the capture right to the console admin role. It adds two pod rights to the console's service account: `update` on `pods/ephemeralcontainers` and `get` on `pods/log`. Both are cluster-wide, because RBAC cannot narrow them to one pod label. It adds the admission policy `<release>-capture`, the SCC `<release>-capture`, and the BFF setting that turns the feature on.

## Step 2: Check the policy and the SCC

Check that both objects exist before the first capture.

```bash
oc --context <context> get validatingadmissionpolicy <release>-capture
oc --context <context> get scc <release>-capture
```

Each command lists one object named `<release>-capture`.

The SCC is the kubevirt-controller SCC plus `NET_RAW`. It is granted to the console's service account only, and that account cannot create pods. Without it OpenShift refuses every capture start, because the SCC check covers the whole virt-launcher pod.

## Step 3: Start a capture

Open the VM in the console and choose how long and what to record.

1. Open **Networked VMs**, then the VM.
2. In **Traffic capture**, set the minutes (1 to 60). Optionally set a filter: a protocol, a port or one peer address.
3. Choose **Start capture**.

The console adds the capture container to the VM's pod. The console writes the line `audit: traffic capture ...` to the BFF log with your name, the VM, the filter and the time. A second start for the same VM is refused while a capture runs. A user without the admin role is refused. A request for more than 60 minutes is refused.

## Step 4: Download the capture

Download the text when the state is `running` or `finished`.

1. Wait until the state of the capture is `running` or `finished`.
2. Choose **Download**.

The file holds one line per packet. A capture of a VM that carried traffic, started and downloaded this way, gave 104 lines. The console writes an audit line for the download too.

## What a capture cannot do

- You cannot stop a capture early. It ends at its time.
- The capture container stays in the pod until the pod restarts.
- A VM that is migrating has two pods. Wait for the migration to end before you start.
- A capture records what the VM's pod sees. Traffic that is dropped before the pod, for example by a VPC security group, is not shown.

## Risks that remain

- The console's service account holds `pods/ephemeralcontainers` update and `pods/log` get on every namespace. RBAC cannot narrow them to virt-launcher pods, because VM namespaces come and go and pod names change. The admission policy is the control for the first right: every update made by that account must be on a virt-launcher pod and add only an exact capture container. The policy does not narrow the log right, so a compromised console could read any pod's log. Switch capture off if that is not acceptable.
- The capture container runs as root with only `NET_RAW`, and `tcpdump` runs with `-Z root`. The pod's own user, 107, would be inherited, and Kubernetes gives added capabilities only to root, so `tcpdump` could not open the interface. The container has no privilege escalation, a read-only root, the default seccomp profile and no mounts.

## Next steps

To remove the feature, set `capture.enabled` back to `false` and run the `helm upgrade` command again. The upgrade removes the right, the pod rights, the policy and the SCC. A capture container already in a pod stays until the pod restarts.

- [Trace a VM network path with the ROVS VPC CNI console](16-traceflow.md) asks whether the rules allow a path, without recording packets.
- [Alert on gateway and site link faults with ROVS VPC CNI](15-alerts.md) raises alerts for gateways and site links.

## Where these come from

- Kubernetes, ephemeral containers: [https://kubernetes.io/docs/concepts/workloads/pods/ephemeral-containers/](https://kubernetes.io/docs/concepts/workloads/pods/ephemeral-containers/)
- Kubernetes, ValidatingAdmissionPolicy: [https://kubernetes.io/docs/reference/access-authn-authz/validating-admission-policy/](https://kubernetes.io/docs/reference/access-authn-authz/validating-admission-policy/)
- OpenShift, managing security context constraints: [https://docs.openshift.com/container-platform/latest/authentication/managing-security-context-constraints.html](https://docs.openshift.com/container-platform/latest/authentication/managing-security-context-constraints.html)
