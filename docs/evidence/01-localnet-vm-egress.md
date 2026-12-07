# Evidence: Give a ROVS LocalNet VM internet egress with VPC CNI lite

Grade: executed. Source: the earlier version of `docs/tutorials/rovs/01-localnet-vm-egress.md`, "executed and proven" on the beta lab cluster, 26 July 2026, operator `main` at `a155bcd`, `clusterMode: rovs`. All outputs on the page are the source's captured outputs. Raw run files were not kept; resource names in the YAML were changed for the page (`nrt-phase2*` became `demo-localnet*`), so the outputs on the page do not show names.

## coordinates
- **Statement:** VLAN 310 and `172.22.194.0/26` inside prefix `172.22.192.0/18` of eu-de-3 were the run's values; VLAN range 1 to 500.
- **Source:** source steps 1.
- **Not captured:** output of the three listing commands.

## cudn-subnet
- **Statement:** the CUDN got subnet `02d7-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee`, status `available`; resource group `Default`; public gateway `pgw-aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee` attached; `vlan-attachments` stayed empty.
- **Source:** source step 2 outputs.

## vm-shape
- **Statement:** `virtualMachineTemplate` holds the VM spec only; `running: true` is gone in KubeVirt 1.7; a `cloudInitNoCloud` volume must exist; 2048-byte inline limit.
- **Source:** source step 3 (first three); the 2048-byte caution and the `Failed`-phase symptom from the `rovs-openshift-virtualization` skill (hit in the e2e scripts, 25 October 2026), not from this page's run.
- **Dropped:** "The operator now catches this with a clearer error."

## vni-attach
- **Statement:** `Ready 172.22.194.4 true`; `ibmcloud ks vni ls` row for VLAN 310 with `Floating=yes`.
- **Source:** source step 4. The column reading in the page (VNI ID, worker, address, MAC, VLAN) is from the row's shape, not a captured header.

## data-path
- **Statement:** guest address `172.22.194.4/26`, default via `172.22.194.1`, resolvers `161.26.0.7` and `.8`, 4 of 4 pings; egress address `203.0.113.227`, `loc=DE`.
- **Source:** source step 5 "Real output".

## Troubleshooting table
- **Source:** source table. Dropped commit hashes: "update to `main` >= 843e805" became "build and install the current operator"; "operator >= a155bcd" for resolvers likewise.
- **Not verified:** that the current operator build contains those fixes (not checked in `git log` for this rewrite).

## Diagram
- Names and addresses in `diagrams/01-localnet-vm-egress.json` are copied from the page. The `Region eu-de` and `Zone eu-de-3` labels come from the source (prefix in eu-de-3).
