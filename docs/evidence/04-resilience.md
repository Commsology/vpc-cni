# Evidence: Test ROVS gateway pod and VM moves with VPC attachments

Source: the page's earlier version (`docs/tutorials/rovs/04-resilience.md`, "T8a" and "T8b"), run 2026-07-27 on the ROVS beta lab cluster, (operator `main`, three workers). Worker-loss figures: `docs/operations/gateway-failover.md` (runs on the DR cluster).

## t8a-move
- **Statement:** pinning the router pod with `spec.pod.nodeSelector` moved the pod and the uplink attachment to the target worker in 23 s; exactly one `ks vni ls` row for VLAN 311 throughout; a deleted pod was recreated at once and Running in 6 s.
- **Source:** old Results table, T8a row.
- **Fixes that this run produced (operator, not reader steps):** (1) `podNeedsRecreation` ignored scheduling, so `nodeSelector` alone did nothing for 5 minutes; (2) no watch on the router pod, so a deleted pod waited about 180 s for the requeue, now `Owns(&corev1.Pod{})`; (3) comparing tolerations and resources with `DeepEqual` churned the pod about once a second, because the API server defaults `not-ready`/`unreachable` tolerations of 300 s; the fix compares `nodeSelector` directly and the other `spec.pod` fields only when set, with a subset check for tolerations. The unit test missed (3) because the fake client applies no defaulting. Commit `655cacd` added drift detection.
- **Not captured:** raw `ks vni ls` rows.

## t8a-egress
- **Statement:** egress after the move showed the gateway FIP (`ip=203.0.113.188` in the run).
- **Source:** old Results table, T8a row. The page does not print the address.

## t8b-migrate and t8b-follow
- **Statement:** VMI moved to another node; the floating attachment followed (`Floating=yes` throughout); a continuous ping across the migration received 198 of 200, exactly 2 packets in a row lost, about 1 s. The old text also gave 2 pings at 0.5 s.
- **Source:** old T8b Step 3 "Result" and Results table.
- **Not captured:** raw ping output. The page's `ping -c 240` command differs from the 200-packet run quoted; the quoted figure is from the run, the command is from the old Step 2.

## worker-loss
- **Statement:** table 1 and the bullets.
- **Source:** old section "Losing the worker that holds the active gateway member"; measured on the DR cluster only, hard reset (sysrq b). Pod removed 56 s after the reset; image pull about 275 s.
- **Not tested:** on the ROVS beta lab cluster.

## Other statements
- Pinned vs floating attachments (`Floating=no`/`yes`): old intro. The ROVS `canFloat` reason is dropped from the page; the page states the behaviour only.
- Step 1, 5, 9 expected agreement of workers: old Step 1 text. Step 9's repeat of step 8 is an instruction, not a measured result.
- "If it fails" table: old "What failure looks like" table, with the commit hash replaced by "an operator version that watches the router pod".
- Not captured: the command output of every step (the old page printed none). Steps state what to check.
- Not tested: `ibmcloud ks vni ls` output columns were not captured; the page names "worker column" from the old text.

## Ping count
- The page's command now sends 200 pings, the count of the recorded run (198 of 200 received). It sent 240 before. The raw ping output was never captured.
