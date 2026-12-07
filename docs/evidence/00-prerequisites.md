# Evidence: Prepare a ROVS cluster for the VPC CNI lite operator

Grade: executed in part. Source: the earlier version of `docs/tutorials/rovs/00-prerequisites.md`, written from the live bring-up of the beta lab cluster on 25 to 27 July 2026, with later additions on a managed lab cluster (17 October 2026) and the multi-site runs (T14i, 27 October 2026). Chart facts were re-read in `deploy/helm/rovs-vpc-cni-lite/values.yaml` and `templates/` on 5 December 2026. Raw output was not kept; every error text below is quoted from the source page.

## platform-nncp
- **Statement:** the add-on ships NNCP `br-eth1` and NNCP `vpc-vlans` (bridge mapping `vpc-vlans` to `br-eth1`); the operator's NNCP would claim `eth1` and re-point the mapping.
- **Source:** source page section 3. The consequence for other tenants is the source's reasoning, not a measured result.
- **Not captured:** output of `oc get nncp`; the page tells the reader what to look for. The VLAN range 1 to 500 is from the source.

## iam-grants
- **Statement:** grants a, b, c, the three error texts, and that `IP Spoofing Operator` and `Bare Metal Advanced Network Operator` do not cover VNIs.
- **Source:** source page section 2a to 2c (error texts quoted as written there).
- **Not tested:** the commands were not re-run for this rewrite. The `<IS_POLICY_ID>` lookup line (`ibmcloud iam service-policies`) is the same command the source gives for the `containers-kubernetes` policy; the source does not say how the `is` policy ID is found.

## iam-optional
- **Statement:** Transit Gateway Editor and the tag, Viewer for the trace, Internet Services Writer, DNS Services Writer with `dnsPublish.allow`.
- **Source:** source page section 2d and 2e, section 4 (publishing VM names). `dnsPublish.allow` confirmed in `values.yaml` (empty list, "as <instance GUID>/<zone ID>").
- **Dropped:** "Tried live on 2026-10-27 (T14i)"; the page says "Writer is enough to point a record at a new address" as a plain result. Pointer to the "traceflow notes in the e2e plan" (not read).
- **Gap:** which role the Transit Gateway route report needs is not known (the source says so).

## operator-values
- **Statement:** Table 2 settings; `vpc.resourceGroupID` and `gateway.image` make the chart refuse to render when empty.
- **Source:** source section 4; `templates/configmap.yaml` (`required` on `vpc.resourceGroupID`) and `templates/deployment.yaml` (`required` on `gateway.image`); `values.yaml` for `nncp.enabled`, `site.name`, `dnsServers`.
- **Resolver pairs:** `161.26.0.10/.11` and `161.26.0.7/.8` are from the source page; not re-measured.
- **Not checked:** the claim that only single-label names with `dhcp.autoReservations` are published (source only).

## image-build
- **Statement:** build in cluster because `de.icr.io` is unreachable from a laptop; `FetchSourceFailed` when the upload is killed; router image digest into `gateway.image`.
- **Source:** source section 5.

## crds-install
- **Statement:** Helm does not upgrade `crds/`; Helm 4 first install fails with `CustomResourceDefinition … not ready. status: Unknown`; apply CRDs first, then `--skip-crds`.
- **Source:** source section 5. The final `get deploy` check is added by the rewrite, built from the deployment name in the source's `rollout restart` line; not run.

## guest-shell
- **Statement:** `virtctl ssh` worked to a LocalNet VM on one cluster and timed out on another; Layer2 VMs cannot be reached by `virtctl`; the serial-console probe works for every topology; the QEMU guest agent is confined by SELinux.
- **Source:** source section 6 (LocalNet timeout seen on a managed lab cluster, 17 October 2026). The probe's 2048-byte note is from the `rovs-openshift-virtualization` skill (KubeVirt admission limit), added as a caution; the probe's size was not measured.
- **Not captured:** output of the probe.

## Diagram
- Names in `diagrams/00-prerequisites.json` (`rovs-vpc-cni-lite`, `br-eth1`, `vpc-vlans`, policies a, b, c) all appear on the page. The Code, Image, IAM and PublicNetwork icons are closest matches; no icon exists for an operator or for the VPC and containers APIs.

## Contradictions and limits in the source
- The source lists IAM grant "c" as needed for `manage-ip-spoofing`, while the private project notes say the reconciler sets spoofing to false when infrastructure NAT is false. The page keeps the role with both actions and does not say the uplink uses spoofing.
- The source calls IAM grants "three (four with multi-site)" and lists d and e; the page treats them as optional grants.

## Page changes of 6 December 2026
- Step 6 now creates the namespace `rovs-vpc-cni-lite`, the service ID's API key and the Secret `rovs-vpc-cni-lite-credentials`, and the build configuration `vpc-cni-lite`. Before, the page started a build in a namespace and from a build configuration that no step created.
- Sources: the namespace and Secret commands follow Task 2 of a private bring-up plan (run on the bring-up cluster, with the name `roks-vpc-cni-lite` then); the build configuration follows the router's `new-build` line on this page; the `apikey` field of the key file follows `ibmcloud iam service-api-key-create --file`; `credentials.secretName` and `credentials.apiKeyField` are in `values.yaml`.
- Not run as written on this page: `service-api-key-create`, the `new-build` for `vpc-cni-lite`, and the Secret check. Gap: run step 6 on a fresh managed cluster and capture the output.
- Added the `clusterID`, `vpc.id`, `vpc.region` and `vpc.zone` values to Table 2, because the chart's values files carry the values of other clusters.
