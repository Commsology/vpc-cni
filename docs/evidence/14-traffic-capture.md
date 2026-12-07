# Evidence: Capture VM packet headers with the ROVS VPC CNI Lite console

Source: the page `docs/tutorials/rovs/14-traffic-capture.md` before the rewrite, the chart `deploy/helm/rovs-vpc-cni-lite` (values.yaml, templates/capture-admission-policy.yaml, capture-scc.yaml), `cmd/bff/internal/handler/captures.go`, and the private lab test plan (not published) (live checks on the DR cluster, 3 Nov 2026, Helm rev 38).

## Limits and rights
- **Statement:** one hour at most; one capture per VM; admin only; the right is `create` on `vpcnetworking/capture`; the console's service account adds the container; the policy pins the container.
- **Source:** old page "Limits that always hold"; policy in `capture-admission-policy.yaml`.
- **Live check:** start, second capture refused (409), viewer refused (403), over an hour refused (400): test plan, "Traffic capture (#279)".

## Download size
- **Statement:** a capture downloaded as 104 lines of packet headers.
- **Source:** test plan, "Traffic capture (#279)". One example, one VM.

## Audit lines
- **Statement:** a start and a download each write `audit: traffic capture ...` with name, VM, filter, time.
- **Source:** old page; code in `captures.go` writes `audit: traffic capture refused` (checked); the start and download variants are stated on the old page and in the test plan ("audit lines").

## Switch on
- **Statement:** `capture.enabled` and `capture.image` (empty = router image); the upgrade adds the right, two pod rights, policy, SCC and the BFF setting.
- **Source:** values.yaml lines for `capture`; old page.
- **Constructed:** the `helm upgrade ... --set capture.enabled=true` command is the pattern of the alerts page (`15-alerts.md`) with the capture value; not captured from a run.

## Checks in step 2
- **Statement:** `oc get validatingadmissionpolicy <release>-capture` and `oc get scc <release>-capture` list the objects.
- **Source:** kinds and names from `capture-admission-policy.yaml` and `capture-scc.yaml`. Not captured from a run; the page states no output.

## SCC
- **Statement:** SCC is kubevirt-controller plus `NET_RAW`, granted to the console's service account only; without it every start was refused.
- **Source:** old page "The security context constraint" ("Found on DR").

## Known limits and risks
- **Source:** old page "Known limits" and "Risks that remain". `-Z root` and uid 107: old page.
- **Dropped:** "The policy needs live proof on a cluster; it has been rendered and checked, not yet run against a real pod." It contradicts the test plan, which records a live pass of capture on DR after three fixes. The page does not repeat it.

## Gaps
- The 128-byte and 100,000-packet limits come from the old page only; not re-checked in code.
- The default console name for the filter words (protocol, port, one peer address) is from the old page.

## Commands checked against the chart, not run
- The `helm upgrade ... --set capture.enabled=true` command and the `oc get validatingadmissionpolicy <release>-capture` and `oc get scc <release>-capture` checks were checked against the chart: `capture.enabled` is in `values.yaml`, and `capture-admission-policy.yaml` and `capture-scc.yaml` name their objects `<fullname>-capture`, where the full name is the release name unless `fullnameOverride` is set. None of these commands was run for this page.
