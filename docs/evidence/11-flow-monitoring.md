# Evidence: Monitor VM network traffic with flow monitoring on ROVS

Grade: executed (prod lab cluster, 30 Oct 2026 live test `test/e2e/rovs/flows.sh`; agent authentication on, run 31 Oct 2026; DR cluster measurements 2 Nov 2026). No marker on the page, because the page-checks forbid dates. Source page before the rewrite: this file's page at `docs/tutorials/rovs/11-flow-monitoring.md`; results in the private lab test plan (not published), section "Flow monitoring T22".

## flow-agents-ready
- **Statement:** every agent pod is Ready after the upgrade; a new VM network needs no change; first rows show about a minute after traffic.
- **Source:** old page section 2; T22 steps 1 to 2 and 9 (no agent process or link left after switch-off).
- **Not tested:** the "about a minute" figure is from the old page, not from a captured run.

## agent-cost
- **Statement:** agent on versus off lowered throughput by 0.26 % (TCP), 2.58 % (32 streams), 2.13 % (disk copy); UDP not slower.
- **Source:** e2e-test-plan, T22 step 5, median of 4 rounds.
- **Dropped from the page:** the earlier first run (5.55 % against the 5 % limit) and the 0.4 %, 2.3 % and 2.1 % earlier runs.

## store-size
- **Statement:** four busy test VMs on three workers gave 1.2 to 2.6 records a minute per worker; store grew about 13.5 KB a day.
- **Source:** old page "Before you start"; measured on the DR cluster on 2 Nov 2026.

## cloud-logs
- **Statement:** Cloud Logs received 38 per-minute rows for four test VMs; chart refuses to render with the switch on and empty fields; console shows expected daily volume.
- **Source:** T22 step 8; old page section 3. The Cloud Logs instance, service ID and key used were deleted after the run.

## Statements from the old page, not re-run for this rewrite
- Internal-range commands, OVN default ranges, the 14-range limit, the console views and missing-data messages, the Splunk, QRadar and IPFIX field lists, the shared-token rotation, the 90 % store cap: old page sections 1, 4, 5, "Good to know".
- Splunk, QRadar and IPFIX delivery: no live run is recorded for them in the test plan. Gap: needs a run against each target.
- Vendor URLs: the old page cites none. The new page has no "Where these come from" section.
- Support statement ("Red Hat does not support the agent"): from the old page; no vendor source recorded.

## Where these come from (added)
- The page cites repository files (test scripts, API types, controllers) and, for 09, 10 and 12, IBM Cloud docs pages. Existence of each cited path was checked in the repository; the IBM pages were not re-read for this pass.
