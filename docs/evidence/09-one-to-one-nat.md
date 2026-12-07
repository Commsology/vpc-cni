# Evidence: Give a ROVS VM its own public address with one-to-one NAT

Grade: executed (live run 21 October 2026, Helm revision 21, 19 of 19 checks; console endpoint checked live on Helm revision 22, plugin 1.7.0). Source: the earlier version of `docs/tutorials/rovs/09-one-to-one-nat.md`; the live test is `test/e2e/rovs/onetoone.sh`.

## ping
- **Statement:** the mapped address answered a ping about a minute after the change.
- **Source:** old page, "In the console": "the mapped address answered a ping about a minute after the change".
- **Not tested:** the step 4 `kubectl describe vng` command; it is a generic read, chosen to show status and events. Not run for this page.

## bff
- **Statement:** the BFF endpoint refused bad input with 400, set and removed a mapping, left other NAT rules alone.
- **Source:** old page "In the console". The console page itself was tested with unit tests only.
- **Not tested:** the console card in a browser.

## live-results
- **Statement:** third address of a /29 works both ways; one SG rule per port covers the range; base address refused; VMs cannot use VPC name servers from a public address.
- **Source:** old page "What the live test showed". The last address of the range was not tried.

## Other statements
- YAML in steps 1 and 3 is the old page's example, split in two. `kubectl apply -f` is the generic way to apply it; not run for this page.
- Four operator rules, `OneToOneOpen` event, HA rebuild one member at a time, single pod recreated: old page sections "Rules the operator checks", "Safety", "What changing a mapping does".
- Gap: removing a mapping by deleting `oneToOne` and re-applying is inferred from the BFF behaviour ("an empty list removes all mappings"). Not run.
- Terms: BFF and connection tracking meanings are from the old page's wording; PAT from its opening paragraph.
- Example addresses `163.1.2.10`, `10.99.0.0/24`, names `my-ns`, `my-uplink`, `my-l2` are the old page's examples.

## Where these come from (added)
- The page cites repository files (test scripts, API types, controllers) and, for 09, 10 and 12, IBM Cloud docs pages. Existence of each cited path was checked in the repository; the IBM pages were not re-read for this pass.
