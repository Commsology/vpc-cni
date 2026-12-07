# Evidence: Understand how the VPC CNI operator reconcilers work

Grade: cited. The page states the design and routes readers; nothing on it was run for this page. The code and custom resource definitions of this repository win over any inherited prose.

## Statements
- **What each reconciler watches and creates.** Source: `pkg/controller/*`, `cmd/manager/main.go`, the private project notes.
- **Diagram `diagrams/operator-internals.json`:** groups the reconcilers as the page's sections do. Reconcilers for tenants, firewall policies, load balancers, site VPNs and sites are not drawn; the page does not cover them.
- **Inherited:** the page began as the earlier operator's description; code wins.
