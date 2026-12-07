# Evidence: Delete ROVS VPC CNI Lite resources in the right order

Grade: executed (a real teardown, 26 and 27 July 2026, ROVS beta lab cluster; operator main branch). Source: the earlier version of `docs/tutorials/rovs/08-teardown.md` in this repo (git history of the `reader` branch's parent). Raw output was not kept.

## vpc-check
- **Statement:** after teardown, the subnet list was `[]`, VNIs `0 matches`, no VLAN attachment, floating IPs `[]`.
- **Source:** old page, section "Verify, VPC side": "A real run of the above returned: subnets `[]`, VNIs `0 matches`, no VLAN attachment, floating IPs `[]`."
- **Not captured:** raw output.
- **Not tested:** the commands as now written in step 7 with `grep` on `<VLAN>` and `<address>`; they are the old page's commands.

## noise
- **Statement:** two optimistic-concurrency errors appear during teardown and the deletes complete.
- **Source:** old page, "Known noise".
- **Not tested:** how often they appear.

## stuck-cudn
- **Statement:** a Layer 2 CUDN stayed in `Terminating` for more than 25 minutes with the OVN message; this operator's finalizer was already released.
- **Source:** old page, "If a CUDN sticks in Terminating" (observed 27 July 2026).
- **Cited behaviour, not tested:** the `SubnetInUse` event and the bounded requeue for `vpc.rovs.ibm.com/cudn-cleanup` come from the old page; the code was not re-read.

## Other statements
- Order VM, gateway, CUDN, namespace; SG rule first: old page "Order".
- Detach-before-delete and log search command: old page "What good teardown looks like in the log".
- Terms (finalizer, VLAN attachment): the VLAN attachment meaning is from `00-prerequisites.md` section 1 and the old page's `ibmcloud ks vni ls` line. Finalizer definition is the standard Kubernetes one, not from the source.
- The claim that a layer deleted out of order leaves billable resources: old page intro ("deleting out of order strands billable resources").
- Dropped from the page: cluster name, dates.

## Where these come from (added)
- The page cites repository files (test scripts, API types, controllers) and, for 09, 10 and 12, IBM Cloud docs pages. Existence of each cited path was checked in the repository; the IBM pages were not re-read for this pass.
