# Evidence: Look up VPC CNI annotations for LocalNet networks

Grade: cited. The page states the design and routes readers; nothing on it was run for this page. The code and custom resource definitions of this repository win over any inherited prose.

## Statements
- **Annotation keys, who sets them, which are required.** Source: `pkg/annotations/keys.go`, `pkg/controller/cudn/reconciler.go`, `pkg/controller/network/helpers.go`, `api/v1alpha1/vpcvirtualmachine_types.go`.
- **Diagram `diagrams/annotations-reference.json`:** the four admin-provided annotation groups and the operator-managed ones, as in the page's tables.
