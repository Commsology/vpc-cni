# Evidence: Understand the VPC CNI operator and its architecture

Grade: cited. The page states the design and routes readers; nothing on it was run for this page. The code and custom resource definitions of this repository win over any inherited prose.

## Statements
- **Components, reconcilers, BFF auth and console plugin ports.** Source: the page's own "Where these come from": the private project notes, `cmd/manager/main.go`, `cmd/bff/internal/auth/gate.go`, `deploy/helm/rovs-vpc-cni-lite/crds/`.
- **Diagram `diagrams/overview.json`:** console, plugin (9443), BFF (8443), manager, router pod and custom resources come from the sections "Components". The OpenShift console icon is the closest generic one.
- **Inherited:** parts of the page describe the earlier full operator; where they differ from the code, the code wins. Not re-checked line by line in this pass.
