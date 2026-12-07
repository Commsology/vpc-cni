# Evidence: Route a ROVS Layer2 VM to the internet through a gateway

Grade: executed. Source: the earlier version of `docs/tutorials/rovs/02-l2-gateway-egress.md`, run on the beta lab cluster, 26 and 27 July 2026, operator `main` at `f082d12`, then corrected on 28 July 2026. Outputs on the page are the source's. Resource names were changed for the page (`nrt-phase3*` became `demo-gw*`, pod `vng-nrt-phase3-gw` became `vng-demo-gw`).

## gateway-create
- **Statement:** a floating IP is required because the uplink VNI has infrastructure NAT off; without it `curl` to `1.1.1.1` and `161.26.0.7` failed from the router pod.
- **Source:** source step 2 ("verified").
- **Correction recorded in the source (28 July 2026):** at first the operator did not set `enable_infrastructure_nat`, so the VPC default (on) applied. Fixed in `ff48766`. SNAT moved from `masquerade` to `snat to <floating IP>` in `5ce5d10`. Measured then: egress sourced from the private uplink IP times out; sourced from the floating IP or the PAR it succeeds.
- **Code check:** `pkg/controller/networkgateway/pod.go`, `egressSNATAddress` and `buildVNGNATScript`: floating IP first, then the PAR base address, else masquerade. The page states this order. The private project notes confirm `EnableInfrastructureNat: false` for VNIs.
- **Dropped from the page:** both correction boxes, commit hashes, the pointer to "05, findings 3 and 4".

## uplink-attach
- **Statement:** `attached=true worker=kube-…-0000032f ip=172.22.194.5 fip=149.81.218.2`; VNI row for VLAN 311 with `Floating=no`; pinned to the worker of the router pod; re-attach when the pod moves.
- **Source:** source step 2 outputs and explanation. Operator builds before `f082d12` created the uplink VNI and never attached it; the page says "an operator build that does not attach it" without a hash.

## uplink-proof
- **Statement:** `curl` in the router pod printed `ip=149.81.218.2`.
- **Source:** source step 2.

## shell-dnat
- **Statement:** a DNAT on port 2222 plus a temporary single-IP security-group rule gave a shell through the floating IP; `virtctl ssh` and `port-forward` cannot reach a Layer2-only VM; the guest agent is confined by SELinux.
- **Source:** source step 4.
- **Added by the rewrite, not run:** the merge patch `{"spec":{"nat":{"dnat":null}}}` that removes the DNAT rule, and the `jsonpath='{.spec.nat}'` check. The source says only "remove both".

## l2-result
- **Statement:** guest `10.99.0.10/24`, default via `10.99.0.1`, resolvers `161.26.0.7/.8`, `ping google.com` 4 of 4, rtt 1.865/2.029/2.211/0.149 ms.
- **Source:** source step 5 "The result".

## Troubleshooting table
- Commit hashes dropped (`29db5cf`, `655cacd`); "operator >= ..." became "build and install the current operator". Not verified that the current build contains them.

## Not covered (gaps)
- PAR ingress, `MultiNetworkPolicy`, Layer2 east-west between two VMs, gateway DHCP and firewall: the source says these were not re-run on ROVS. The page states them as outside its scope.
- Source text that no longer matches itself: the source's opening diagram showed `masquerade` and its step 2 later said SNAT renders to the floating IP; the page follows the code.

## Diagram
- Names and addresses in `diagrams/02-l2-gateway-egress.json` are on the page. `Router` is the closest icon for the router pod; no pod icon exists.

## Commands checked against the chart, not run
- The merge patch on `spec.nat.dnat` and the `jsonpath='{.spec.nat}'` check: `dnat` is a field of `spec.nat` in the `VPCNetworkGateway` CRD and `vng` is its short name. Checked against the CRD, not run.
