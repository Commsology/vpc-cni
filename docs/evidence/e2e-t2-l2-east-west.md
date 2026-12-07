# Evidence: Isolate two VMs on a Layer2 network with ROVS VPC CNI Lite

Source: the page `docs/tutorials/ryo/e2e-t2-l2-east-west.md` before the rewrite (scenario T2 of the private lab test plan (not published)), executed on a single-node RYO cluster in July 2026. The cluster has since been deleted.

## Outputs kept
- VVM status lines with the generated MACs and `No resources found` for `oc get vni`: old page step 2.
- Baseline: 3 of 3 pings, marker page `e2e-t2 vm-a OK`: step 3.
- With the policy: 0 of 3 pings, marker page returned: step 4.

## Statements
- Layer2 needs no `vpc.rovs.ibm.com` annotations and no VPC resources: old page intro and step 1. The old page compares with the four annotations on the LocalNet CUDN in the T1 tutorial.
- `ipConfig: static` needs `address` and `prefixLength`; `gateway` optional: old page step 2.
- The policy's `from` is the segment CIDR: old page step 4.

## Constructed or changed
- `oc apply` lines and file names: the old page showed manifests without the apply command.
- Kube context `sno1` became `<context>`.
- The second VM's manifest is described by the change list the old page gave ("change the name, volume name, IP and marker text").

## Dropped
- Date of the run, the result summary table, "Operator fixes this scenario produced: none".
- "Not yet run: T2b (nil-uplink VPCNetworkGateway routing between two L2 segments with dnsmasq DHCP)": a test-plan status.

## Gaps
- The page says not to follow it on ROVS because it sits in the RYO folder and the RYO landing page says so. Nothing in the source says Layer2 behaves differently on ROVS.
- The same note on `running: true` as in `e2e-localnet-vvm-ping.md`.

## runStrategy
- Same change as `e2e-localnet-vvm-ping.md`: `runStrategy: Always` replaces `running: true`. Not re-run.

## Where these come from (added)
- The page cites repository files (test scripts, API types, controllers) and, for 09, 10 and 12, IBM Cloud docs pages. Existence of each cited path was checked in the repository; the IBM pages were not re-read for this pass.
