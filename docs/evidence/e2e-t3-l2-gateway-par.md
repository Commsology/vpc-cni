# Evidence: Publish a VM on a public address with ROVS VPC CNI Lite

Source: the page `docs/tutorials/ryo/e2e-t3-l2-gateway-par.md` before the rewrite (scenario T3 of the private lab test plan (not published)), executed on a single-node RYO cluster in July 2026. The cluster has since been deleted. Code read in this repository: `pkg/controller/networkgateway/pod.go`, `pkg/controller/networkgateway/reconciler.go`, `api/v1alpha1/shared_types.go`.

## Outputs kept
- Gateway status JSON (IDs replaced): old page step 4. Ready in under a minute: old page result summary.
- Multus annotation with the uplink address and the public address range address: old page step 4.
- Ping 4 of 4, also after the router pod was recreated: steps 5 and result summary.
- Marker page on port 443 and `rc=28` on port 22: step 6.
- Ping from the router pod 100 % loss and public 443 still served: step 7.
- Delete log lines (clock times removed, IDs replaced): step 8.

## Public addresses in OVN port security
- **Statement:** the uplink attachment must list the uplink address and the public address range address, or inbound frames are dropped before the pod; the operator recreates the router pod when the annotation changes.
- **Source:** old page "Fixes this scenario produced". The code agrees: `uplinkAddresses` in `pod.go` adds `Status.PublicAddressRangeCIDR` and the floating IP.
- **On the page:** a prerequisite on the operator build, with the check in step 4. The history of the bug (0 packets on net1 before the fix) is dropped.

## Uplink VNI and infrastructure NAT
- **Statement:** the page says the operator runs the uplink VNI with infrastructure NAT off, so public traffic arrives un-NAT'd.
- **Source:** the comment in `uplinkAddresses`, `pod.go` lines 313 to 318.
- **Contradiction in the source:** a note at the end of the old page says the run predates a later change and its uplink VNI was created with `enable_infrastructure_nat=true`, the API default, although the diagram said `false`. PAR ingress passed anyway. That difference was not re-tested on RYO. The page states the design; the measured value is recorded here.

## NAT rules
- **Statement:** an empty `externalAddress` in a DNAT rule matches the gateway's public address.
- **Source:** `pod.go` (DNAT loop, "Documented default for an empty externalAddress") and `shared_types.go` (`DNATRule`). The old page listed this as an open gap, later closed. The rule in this tutorial has no `externalAddress`, as run.
- **Gap:** the old page says the SNAT rule masquerades to the uplink VNI address. Later code translates to the floating IP, then the public address range base address, and masquerades only when there is none (`pod.go`, SNAT loop). The run was not repeated after that change, so the page does not name the translated address.

## Delete by identity
- **Statement:** deleting the gateway deletes the VLAN attachment by its recorded ID on its recorded server.
- **Source:** old page step 8, log lines.

## Constructed or changed
- `oc apply` lines and file names; `oc get vng ... -o jsonpath='{.status}'`.
- The VM manifest is by reference to the T2 template with the `networks` block shown, as the old page did.
- Placeholders for the VPC ID, zone, resource group, ACL, security group, address prefix, public address and kube context.

## Dropped
- The result summary table, the date, the operator log clock times, and the closed-gap history.

## Gaps
- Command `ibmcloud is vpc-address-prefix-delete <prefix-id> --vpc <vpc-id> -f` is as the old page had it; the usual CLI synopsis puts the VPC first. Not checked, because the CLI was not logged in.
- The two IBM Cloud links were added in the rewrite, because the source cited no vendor page. Each answered HTTP 200 when added; their content was not compared with the page.
- The same note on `running: true` as in `e2e-localnet-vvm-ping.md`.

## Infrastructure NAT, on the page
- The page now states the design (NAT off) and the recorded run (NAT on, ingress passed). Not re-tested.
