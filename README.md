# Build and install VPC CNI on OpenShift Virtualization

VPC CNI is a Kubernetes operator that gives virtual machines on OpenShift bare metal clusters their own subnets, virtual network interfaces and gateways in an IBM Cloud VPC.

VPC CNI is not an IBM product. It is not supported by IBM, and IBM does not publish it. It is the work of one author, who publishes it as source code under the Apache-2.0 licence.

## Terms used in this page

- **ROVS:** Red Hat OpenShift Virtualization Service on IBM Cloud. A managed OpenShift cluster that runs virtual machines on bare metal workers.
- **VPC:** virtual private cloud. The IBM Cloud network that holds the subnets, interfaces and gateways that the operator creates.
- **VNI:** virtual network interface. A VPC resource that gives a virtual machine its MAC address and its IP address in the VPC.
- **LocalNet:** an OVN-Kubernetes network that connects a virtual machine straight to a VLAN on the worker's physical network.
- **Helm chart:** a package of Kubernetes files that installs the operator.

## Why some names say "lite"

The product is called VPC CNI. The Helm chart is named `rovs-vpc-cni-lite`, the images are named `vpc-cni-lite`, and the Go module is named `github.com/IBM/rovs-vpc-cni-lite`. These names are built into the code and into the clusters that already run it, so renaming them is separate work. The module name does not mean that IBM publishes the code.

## Status

- The operator has no stable release. Its API version is `v1alpha1`, so field names and behaviour can change.
- It was built and tested on managed ROVS clusters and on a cluster on a VPC that the author owns. The tutorials on [commsology.com](https://www.commsology.com/tools/vpc-cni-lite/) describe each test.
- It has no support and no service level.

## Requirements

- An OpenShift cluster with OpenShift Virtualization on IBM Cloud bare metal workers, either a ROVS cluster or a cluster in your own VPC.
- Cluster administrator access, and an IBM Cloud service ID with the permissions that the first tutorial lists.
- Go 1.26 or later, to build and test the code.
- `podman` or `docker`, to build the images. The Makefile uses `podman` unless you set `CONTAINER_ENGINE`.
- A container registry that your cluster can pull from.
- `helm`, `oc` and `kubectl`, to install the chart.

## Build the images

The published images are in a private registry, so you build your own. VPC CNI has four images: the operator, the backend service for the console plug-in (`bff`), the console plug-in and the gateway router.

Run the unit tests first.

```bash
go test ./...
```

Build and push the operator, the backend service and the console plug-in with the Makefile. Replace the registry with yours. The default is a private registry that you cannot push to.

```bash
make docker-build-all docker-push-all \
  REGISTRY=registry.example.com/<namespace> VERSION=v0.1.0
```

Build and push the router image from the `router/` folder.

```bash
podman build -t registry.example.com/<namespace>/vpc-cni-lite-router:v0.1.0 router/
podman push registry.example.com/<namespace>/vpc-cni-lite-router:v0.1.0
```

The chart pins every image by digest. Read the digest of each pushed image from your registry, for example with `skopeo inspect docker://<image>:<tag>`.

## Install the chart

1. Copy `deploy/helm/rovs-vpc-cni-lite/values-example.yaml` to a new file and replace every value in angle brackets with your own: the cluster ID, the VPC ID, the zone, the region and the resource group ID. Replace the registry names and digests with the images that you pushed.
2. Create the namespace and the Secret that holds the API key of the service ID. The tutorial "Prepare a ROVS cluster" gives the commands and the permissions that the service ID needs.
3. Install the custom resource definitions, then the chart. Helm does not upgrade files in a chart's `crds/` folder, so apply them yourself.

```bash
kubectl apply --server-side --force-conflicts \
  -f deploy/helm/rovs-vpc-cni-lite/crds/

helm upgrade --install rovs-vpc-cni-lite deploy/helm/rovs-vpc-cni-lite \
  --namespace rovs-vpc-cni-lite --create-namespace \
  -f my-values.yaml --skip-crds
```

`make deploy HELM_VALUES=my-values.yaml KUBE_CONTEXT=<context>` runs the same two commands.

## Tutorials and reference

The step-by-step tutorials, the reference pages and the test evidence are at [www.commsology.com/tools/vpc-cni-lite](https://www.commsology.com/tools/vpc-cni-lite/). The same pages are in the `docs/` folder of this repository. The operations and reference pages are at [www.commsology.com/tools/vpc-cni](https://www.commsology.com/tools/vpc-cni/).

## Contributions

This repository does not accept pull requests or issues. It is published from a private source repository, and each publish replaces the files here. Use the contact details on [commsology.com](https://www.commsology.com) to get in touch.

## Licence

Apache-2.0. See `LICENSE`.
