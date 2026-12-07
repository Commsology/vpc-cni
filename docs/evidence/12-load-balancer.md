# Evidence: Create a VPC load balancer for VMs on a ROVS cluster

Grade: executed in part (prod lab cluster, Helm rev 39 to 46, 25 and 26 Oct 2026; DR cluster for the https and persistence checks). No marker on the page, because the page-checks forbid dates. Results in the private lab test plan (not published), sections "Load balancer T16", "T16b", "T16c", "T16d" and "Network load balancer gate".

## lb-private-http, lb-ready
- **Statement:** a private application load balancer was made in the LocalNet subnet; both members healthy; a client got 200; a `reject` rule gave 403; relabel and stop of a member followed in status and the client still got 200; delete removed the VPC load balancer.
- **Source:** T16 (`test/e2e/rovs/lb.sh`), 19 of 19 checks.
- **Not tested:** other read-back fields (connection limit, proxy protocol), and a measurement of drops when members change. The redirect rule in the page's example was not part of the run: the run used a reject rule.

## lb-https
- **Statement:** https with a Secrets Manager certificate served 200; cookie persistence kept a client on one member; replacing members dropped no requests and a 100 MB download finished.
- **Source:** old page "Not verified" section, settled on the DR cluster under issue 141. Raw output not in this repo.

## lb-gateway-engine
- **Statement:** a segment load balancer with TCP and UDP ran on the gateway engine.
- **Source:** T16c (`lb-gw.sh`, 19 of 19) and T16d (`lb-gw-fip.sh all`, 20 of 20, HA gateway with a floating IP).
- **Gap:** high-availability failover and a public load balancer on a floating IP were not run in T16c. The page states failover behaviour as design.

## Other statements
- UDP cannot use the VPC load balancers: `nlb-gate.sh` and `lb-gate.sh` (25 Oct 2026).
- IAM role for certificates (Writer; Reader fails with `Certificate instance CRN ... is not authorized`): old page section 5, recorded without a run file.
- Refusals, quotas, console behaviour, gateway rules: old page sections 8, 9, 10 and Quotas.
- Public load balancer (T16b, 7 of 7) is not described in a step; the page only states `exposure: public`.
- Vendor URLs: the old page cites none.

## Where these come from (added)
- The page cites repository files (test scripts, API types, controllers) and, for 09, 10 and 12, IBM Cloud docs pages. Existence of each cited path was checked in the repository; the IBM pages were not re-read for this pass.
