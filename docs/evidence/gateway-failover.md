# Evidence: gateway-failover.md

Test history moved off the page. Source: the previous text of docs/operations/gateway-failover.md and the code named below.

| Statement on the page | Source |
|---|---|
| Hard-reset failover proven on the disaster-recovery (DR) cluster, runs 1 to 6 under issue #524; the production cluster ran the same build (Helm revision 140) and was not reset-tested | Previous page, "What is proven" |
| One promotion for two replicas: unit tests only | Previous page; `ha_epoch_guard_test.go`, `ha_stale_pass_test.go` |
| Standby pod on a lost worker removed in 56 s (run 7, DR) | Previous page |
| Registry-pull delay about 275 s on DR | Previous page |
| Timings 5.0 to 7.5 s: run 6 (5.8 / 7.1 / 7.5 s) and run 7 (5.0 / 5.4 / 6.5 s); earlier runs under issue #140 up to about 52 s | Previous page, "Measured timings" |
| Slow inbound gap in two runs was Ceph disk writes in the test web server | Previous page |
| Work merged under issues #140, #524 and #538 (pull requests #525 to #545) | Previous page |
| Defaults 1 s and 3 misses; minimums 500 ms and 2 | `api/v1alpha1/vpcnetworkgateway_types.go`, `HATiming` |
| Lease stale after 2.5 s | `pkg/controller/networkgateway/lease_watch.go`, `defaultLeaseStaleAfter` |
| 5 witness vetoes; 0.4 s witness wait | `ha.go`, `maxWitnessVetoes`; `ha_client.go` comment |
| 5 minute hold for a second failover of a member that still answers | `ha.go`, `failoverFlapWindow` |
| `StandbyLost` event | `ha.go` |
| `replicas: 2`, PodDisruptionBudget only at 2 or more | `values.yaml`; `tests/render-check.sh` |
| Lease duration 8 s | `cmd/manager/leaderelection.go`, `defaultLeaseDuration` |

## Diagram and next steps (added)
- `diagrams/gateway-failover.json` draws the sections "How failover works", "Why only one promotion wins" and "The standby witness check". The worker split (A lost, B, C) is illustrative: the page does not say where the status object or the third replica runs, so the diagram only shows the order of events.
- Next steps link to `docs/reference/overview.md` and the resilience tutorial; both exist.

## Test coverage (moved from the page)

| Claim | Status |
|---|---|
| Failover when the worker with the active member is hard reset and the operator leader runs on the same worker | Tested live on a disaster-recovery cluster, six runs. A second cluster ran the same build but was not reset-tested |
| Only one promotion when two operator replicas see the failure | Tested by unit tests: two reconcilers on one fake client gave one epoch bump. In the live runs, one replica acted at a time |
| The standby pod on a lost worker is removed within about a minute | Tested live: 56 seconds in one run |
| The new standby then starts quickly | Not guaranteed. See "When the standby's worker is lost" |
| A live follower acts while the leader is also alive and both see the failure | Not tested live |

## Measured timings (moved from the page)

The test was a hard reset (`sysrq b`) of the worker that holds the active member, on a disaster-recovery cluster. The gaps in the table include the 8 seconds or so that the node takes to die after the command.

| Gap | Measured | Goal |
|---|---|---|
| Segment | 5.0 to 5.8 s | 8 s |
| Outbound | 5.4 to 7.1 s | 20 s |
| Inbound | 6.5 to 7.5 s | 20 s |

These come from two runs on the final build. Earlier runs were much slower, up to about 52 seconds, before detection ran on every replica. Two runs showed a longer inbound gap. The test web server was waiting on Ceph disk writes while the lost worker's disks were marked down. It was not a gateway fault, and the web server no longer logs to disk.

These gaps were measured on one cluster. They describe what this build did in that test. They are not a promise.

On the page: the sentence "traffic on the segment, outbound and inbound paths resumed after gaps of 5.0 to 7.5 seconds" is the range of the Segment, Outbound and Inbound rows above. The short description says "within 8 seconds": the segment goal is 8 s and the longest measured gap was 7.5 s.
