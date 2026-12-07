# Evidence: Trace a VM network path with the ROVS VPC CNI Lite console

Source: the page `docs/tutorials/rovs/16-traceflow.md` before the rewrite; `deploy/helm/rovs-vpc-cni-lite/values.yaml` (`traceflow.probe`) and `templates/traceprobe-admission-policy.yaml`; the private lab test plan (not published) (T19, T19a to T19f, T19b, T19c); `cmd/bff/internal/handler/traceflow_probe.go`.

## Rules-based trace (step 1)
- **Statement:** the hops listed, the verdict rule (Cannot tell, never Allowed), nothing sent.
- **Source:** old page "The rules-based trace".
- **Live check:** T19 on the production-like cluster (27 Oct 2026, Helm rev 63) and `traceflow.sh` 21 of 24 on the DR cluster; the three failures were FirewallPolicy cases where the cluster network had `useMultiNetworkPolicy: false`. Prod passed.

## Transit Gateway hop
- **Statement:** a trace to a peer-announced address shows a forwarded Transit Gateway hop.
- **Source:** test plan T19a to T19f (DR cluster, Helm rev 59): checks (a), (b), (c), (e) passed; (d) not run.
- **Not on the page:** the hop is mentioned only in the list of hops; the page gives no more detail than the old page.

## Site VPN hops (step 2)
- **Statement:** route mode, policy mode and gateway-pod VPN behaviour; states `Up`, `Down`, `Connecting`, `Disabled`; "not checked" cases.
- **Source:** old page "Site VPN hops".
- **Not run live:** test plan T19c, "owed, never run live" (code merged and unit-tested only). The page states the behaviour as documented behaviour.

## Real test packet (steps 3 to 5)
- **Statement:** commands, source address rule, four results, agree/differ labels, limits, audit lines.
- **Source:** old page; commands and policy text match the comments in `traceprobe-admission-policy.yaml` (checked); audit line prefix `audit: traceflow probe` checked in `traceflow_probe.go`.
- **Not run live:** test plan T19b, "owed, never run live"; rendered and unit-tested only.
- **Constructed:** `helm upgrade ... --set traceflow.probe.enabled=true` follows the pattern of the alerts page; `oc get validatingadmissionpolicy <release>-traceprobe <release>-traceprobe-owner` from the template names. No output captured.

## Second policy
- **Statement:** `<release>-traceprobe-owner` lets only the operator create a pod with a gateway as owner, or use the `vng-router` service account, and locks owner references, images and ephemeral containers of such a pod.
- **Source:** the comment block of the template (lines 76 to 88). The old page described a residual risk (anyone who can create pods could make a `vng-` pod with a container named `gateway`). The template closes that with this policy, so the page keeps only the `pods/exec` cluster-wide risk. The code wins.

## Dropped
- "The policy and the exec transport have been rendered and unit-tested, not run against a real cluster. See the e2e plan, T19b": it is test status; recorded here.

## Commands checked against the chart, not run
- `traceflow.probe.enabled` exists in `values.yaml`, and `traceprobe-admission-policy.yaml` names the two policies `<fullname>-traceprobe` and `<fullname>-traceprobe-owner`. Checked against the chart; the commands were not run, because the probe is rendered and unit-tested only (test plan T19b).
