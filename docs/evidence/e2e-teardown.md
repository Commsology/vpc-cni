# Evidence: Delete a VM and its VPC resources with ROVS VPC CNI Lite

Source: the page `docs/tutorials/ryo/e2e-teardown.md` before the rewrite, which followed the T1 stack on a single-node RYO cluster in July 2026. The old page gives commands and expected outcomes as comments, not captured output. Code read: `pkg/controller/network/helpers.go` (`MaxSubnetDeleteAttempts = 8`), `pkg/controller/cudn/reconciler.go`.

## Order and cascade
- **Statement:** delete the VM first, because the running pod holds the NAD and blocks `user-defined-network-protection`; deletion cascades through owner references and finalizers.
- **Source:** old page, intro note and steps 1 and 2.

## Subnet delete behaviour
- **Statement:** the subnet is deleted only with no active reserved IPs; teardown requeues keeping the finalizer; after 8 attempts the subnet is kept, a `SubnetInUse` event is logged and the finalizer is released.
- **Source:** old page step 2 and troubleshooting. The constant of 8 is checked in `helpers.go`. The `SubnetInUse` event name is from the old page, not searched in code.

## Checks
- **Statement:** each check prints a "gone" message or empty list.
- **Source:** the old page's commands and `|| echo` messages. No output was captured; the page states what each command prints from the shell logic.

## Public gateway
- **Statement:** a public gateway on the subnet does not block the subnet delete; the shared gateway stays.
- **Source:** old page note after step 2.

## Dropped
- The VPC ID of the lab cluster (now `<vpc-id>`); the region `eu-de` (now `<region>`); no dates were on the page apart from the series' own.

## Gaps
- The page used the names `afk-vm`, `afk-localnet` and `afk-e2e` from an earlier version of the LocalNet tutorial. On 6 December 2026 they were changed to the names the current tutorial creates: `e2e-t1-vm`, `e2e-t1-localnet` and `e2e-t1`.
- The link to `../rovs/08-teardown.md` for ROVS clusters is by its current title; the old RYO landing page lists the ROVS teardown as the equivalent.

## Where these come from (added)
- The page cites repository files (test scripts, API types, controllers) and, for 09, 10 and 12, IBM Cloud docs pages. Existence of each cited path was checked in the repository; the IBM pages were not re-read for this pass.
