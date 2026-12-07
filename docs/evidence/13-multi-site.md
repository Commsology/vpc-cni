# Evidence: Run one Active and one Standby site on ROVS clusters

Grade: executed in part (prod and DR lab clusters, 26 and 27 Oct 2026). No marker on the page, because the page-checks forbid dates. Results in the private lab test plan (not published), sections "Multi-site T14c", "T14g", "T14h" and "T14i". The design is in a private spec.

## site-baseline
- **Statement:** with prod Active and DR Standby at epoch 1, DR denies the shared range on its own connection, both sites Ready, each site's VM answers with its site name, route report lists the range on prod only.
- **Source:** T14c checks 1 to 3 (`multisite-site.sh`, 23 of 23). The test range was 10.254.10.0/24; the page uses 10.240.64.0/24 from the old page's example.

## swap
- **Statement:** swap to DR took 154 s (first run) and 192 s (rerun); swap back 97 s and 148 s; no route report listed both sites; route report matched the baseline after cleanup.
- **Source:** T14c checks 4 to 8. The page says "two to three minutes" from the old page.

## standby-modes
- **Statement:** Warm to Active took 25 s, PilotLight to Active 46 s (37 s in the first run); the floating IP kept its address.
- **Source:** T14g (`multisite-gateway.sh`, 13 of 13). Plan: a first run left the gateway without its floating IP binding for 900 s, no cause found; the rerun passed.

## public-names
- **Statement:** the record followed the Active site (swap to DR 216 s, back 196 s); public resolvers answered with the new address; a hand edit was set back with `PublicNameOverwritten`.
- **Source:** T14i (`multisite-dns.sh`, 15 of 15) on a CIS trial instance.
- **Contradiction in the old page:** its banner says T14i passed, but its section 9 said "built with mocked tests only; no CIS instance was available". The test plan records the live run, so the page follows the test plan.

## Not tested (gaps)
- **Heartbeat (step 9):** not run live (issue 265 needs two buckets and service IDs). The commands and values are the old page's. Needs a run on two buckets.
- **VPN backup link (step 8)** and **trace through the Transit Gateway (console section):** no live run recorded.
- **Force activation (step 5)** and **the console Activate and Standby buttons:** the console buttons passed T14h (13 of 13); force has no live run recorded.
- **`make sitecheck`:** no run recorded in the test plan.
- Vendor URLs: the old page cites none.

## Where these come from (added)
- The page cites repository files (test scripts, API types, controllers) and, for 09, 10 and 12, IBM Cloud docs pages. Existence of each cited path was checked in the repository; the IBM pages were not re-read for this pass.
