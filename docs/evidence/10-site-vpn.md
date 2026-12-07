# Evidence: Connect ROVS VMs to another site with a VPC site VPN

Grade: executed (live run 21 October 2026, Helm revision 27). Route mode: 28 of 28 checks on revision 25 and 30 of 31 on revision 27. Policy mode: 21 of 21. Source: the earlier version of `docs/tutorials/rovs/10-site-vpn.md`; live test `test/e2e/rovs/vpn.sh` (`MODE=policy` for policy mode).

## status
- **Statement:** phases `Provisioning`, `Ready`, `Failed`; connection states `Up`, `Down`, `Disabled`; one refused connection does not stop the others; console under Security, Site VPN.
- **Source:** old page, "Read the status". Output was not captured on the page.

## key
- **Statement:** the operator sends a changed key within about five minutes; an up tunnel keeps its old key until it rekeys; a deleted Secret leaves a live connection as it is.
- **Source:** old page status block and "Changing the key". The one miss in the route-mode run was the test's own key check, which was wrong (an up tunnel keeps its old key until it rekeys). The check now reads the key back from VPC. The route-mode key step was not re-run with the corrected check; the policy-mode run, which includes it, covers the same code.
- **Not tested:** the `--dry-run=client ... | kubectl apply` command in step 5. It is a standard way to replace a Secret, written for this page, not from the source.

## Other statements
- Secret label, `VPCSubnet` /28, one route-mode gateway per zone, immutable `mode`, `subnetRef`, `gatewayID`, `gatewayID` reuse, disable, delete, refusals, admission policy (28 Secrets), allow list `siteVpn.allowedRoutingTableIDs`: old page, sections 1, 2, "Good to know". Chart values confirmed present in `deploy/helm/rovs-vpc-cni-lite/values.yaml` (`allowedRoutingTableIDs`, `admissionPolicy`); `siteVpn.admissionPolicy.enabled` exact path not re-read.
- Step 4's YAML (`enabled: false`) is the old page's field name; the full connection snippet was not in the old page.
- Delete order "routes before their connection": old page says routes "are removed before their connection". The remaining order is inferred from "removes routes, connections and the gateway it made".
- `vsv` short name: old page. Example addresses `203.0.113.10` and `192.168.50.0/24` are the old page's.

## Where these come from (added)
- The page cites repository files (test scripts, API types, controllers) and, for 09, 10 and 12, IBM Cloud docs pages. Existence of each cited path was checked in the repository; the IBM pages were not re-read for this pass.
