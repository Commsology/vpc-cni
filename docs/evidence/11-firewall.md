# Evidence: Control VM traffic with the ROVS VPC CNI Lite firewall

Grade: executed (live scenarios on a ROVS lab cluster, 25 October 2026, Helm revision 37). `test/e2e/rovs/firewall.sh` 32 of 32; `firewall-l2.sh` (secondary Layer 2 network, no VPC security group made) 12 of 12; `firewall-primary.sh` (pod network and a primary Layer 2 UDN) 31 of 31; `firewall-gate.sh` 18 of 18 (OVN enforces such policies on LocalNet ports); `firewall-scale.sh` (200 VMs, 50 rules). Source: the earlier version of `docs/tutorials/rovs/11-firewall.md`. The old page described the firewall as "partly deployed: parts 1 to 3 of 4".

## scenario
- **Statement:** the commands, states (`Enforced`, `Pending`, `NotEnforceable`), console columns and chips in step 4.
- **Source:** old page sections 4 and "In the console". The console page's text was not re-checked in a browser.
- **Not captured:** output of the `kubectl get` commands.

## logging
- **Statement:** logging is per namespace; the annotation on a generated policy object left ACLs at `log=false`; on the Namespace it set `log=true` and gave both line kinds.
- **Source:** old page 5b "Live finding" (production cluster). The earlier per-rule `log` field was removed because it never worked.

## scale
- **Statement:** Table 1 and the bullets under it.
- **Source:** old page "Measured at 200 VMs" (T17d, 25 October 2026). Raw output not kept.
- **Fixed by this run:** a group at the VPC rule limit used to get stuck part-way; now the group opens.

## Faults found and fixed (kept as reader guidance)
- VM with an inbound deny lost replies to its own outbound traffic: OVN on a LocalNet port tracks connections only for a direction with an allow rule; generated rules now write both directions. A hand-written `MultiNetworkPolicy` that denies one direction only still has this fault. Page: "When something is wrong".
- The VPC security group never reached a VM; a new VM now waits for the group. Page: step 7.

## Gaps (dropped from the page, not settled)
Old section "Check on the first live run" listed checks that were never recorded as done:
- `kubectl explain multi-networkpolicy.spec.ingress.ports.endPort` must exist, or a range such as 8000-8100 becomes 8000 only.
- `resourceVersion` of a generated rule must not change over two passes.
- A rule with `enforce: PerimeterToo`: read the group with `ibmcloud is security-group <id>`; a second pass must change nothing; check whether the VPC rewrites a `/32` rule.
- The service ID needs the VPC `Editor` role to create security groups: "Not yet checked." Step 7 says only that the service ID needs the right to list and create security groups. A missing right showing as `Pending` with the error is also unchecked.
- Whether a new security group carries an explicit outbound rule (does not affect safety).

## Other statements
- Step 5's `kubectl patch` command is written for this page from the field `spec.suspended: true`; not run.
- Step 3, 7, 8 YAML and behaviours: old page sections 3, 6, 7. Short names `fwp`, `wlg`, scope Cluster for `FirewallPolicy`: confirmed in the CRDs under `deploy/helm/rovs-vpc-cni-lite/crds/` (`wlg` not re-read).
- Old limits sentence "Limits of this layer, found in review and left as they are" kept as "Limits of this layer"; "A guard that blocks such edits is not built yet" is stated as "does not exist".
- Terms (ACL, fail closed): `ACL` and `fail closed` explained from the old page's own usage.
- Old page named network access control lists as "not used, by decision": kept in the VPC layer limits.
- Dropped: cluster name, Helm revision, dates, test IDs.

## Commands checked against the chart, not run
- The `kubectl patch fwp ... spec.suspended` command: `fwp` is the `FirewallPolicy` short name and `suspended` is a boolean in its CRD spec. Checked against the CRD, not run.

## Where these come from (added)
- The page cites repository files (test scripts, API types, controllers) and, for 09, 10 and 12, IBM Cloud docs pages. Existence of each cited path was checked in the repository; the IBM pages were not re-read for this pass.
