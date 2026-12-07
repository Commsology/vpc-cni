# Evidence: Give a VM a floating IP on a LocalNet with ROVS VPC CNI Lite

Source: the page `docs/tutorials/ryo/e2e-localnet-vvm-ping.md` before the rewrite (scenario T1 of the private lab test plan (not published)), executed on a single-node RYO cluster in July 2026 (operator `main` at `c7d2be1`, Helm revision 40). The cluster has since been deleted. Every output on the page is from that run, with IDs shortened and the floating IP replaced by `<FIP>`.

## Provisioning results
- **Statement:** the CUDN annotations appeared after about one minute; the VPC side of the VM was `Ready` after about one minute; guest boot took 2 to 5 minutes.
- **Source:** old page steps 2 and 3; result summary ("about 1 min", "about 1 min").

## Outputs kept
- Annotation lines (subnet-id, subnet-status, vlan-attachments, nncp-name): step 2 output. IDs and the node name replaced.
- VVM status line with MAC `02:00:02:CC:12:BC`, IP `10.50.50.5`, VNI name: step 3 output. Floating IP replaced by `<FIP>`.
- Ping output (4 sent, 4 received, ttl 57, 5.08 ms): step 4 output.
- `rc=28` for port 22 and the marker page for port 443: step 5.
- MNP result (`rc=28` from the client, marker page from the internet): step 6.

## Security group scope
- **Statement:** the VNI carries only `e2e-t1-vm-sg`, with `enable_infrastructure_nat: true`; the group targets only `e2e-t1-vm-vpcnet`.
- **Source:** old page step 3, "Confirm the SG really is scoped". The code agrees: `pkg/controller/vpcvm/reconciler.go` sets `EnableInfrastructureNat: true`.
- **Not captured as raw output:** the page states what the two commands show; the source gave the values as comments.

## Required annotations
- **Statement:** four annotations are required and reported one at a time; the VLAN is not taken from `spec.network.localnet.vlan.access.id`.
- **Source:** old page step 2 note; not re-checked in code.

## Constructed or changed
- The `oc apply` lines and the file names (`e2e-t1-localnet.yaml` and others): the old page showed manifests without saying how to apply them.
- Lab values replaced by placeholders: VPC ID, zone `eu-de-1`, resource group ID, ACL ID, public gateway ID, kube context `sno1`, node name, floating IP.
- The `--context sno1` pin became `--context <context>`.

## Dropped
- The result summary table, the line "Operator fixes this scenario produced: none", the date of the run and the date the mutating webhook was removed. They are test history.
- The VLAN note "300 is demo2's" (a lab detail).

## Gaps
- `running: true` is in the VM template, as run. `docs/tutorials/README.md` and the RYO landing page say KubeVirt 1.7.x rejects it on ROVS. This tutorial is for RYO and was run with it. Not re-tested.
- The IBM Cloud links in "Where these come from" were added in the rewrite, because the source cited no vendor page. Each answered HTTP 200 when added; their content was not compared with the page.

## runStrategy
- The manifest now uses `runStrategy: Always`, because KubeVirt 1.7.x rejects `running: true`. The recorded run used `running: true`; the changed manifest was not re-run.
