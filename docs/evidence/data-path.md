# Evidence: Trace VM traffic through the VPC CNI data path

Grade: cited. The page states the design and routes readers; nothing on it was run for this page. The code and custom resource definitions of this repository win over any inherited prose.

## Statements
- **Hops, MAC identity, IP assignment, live migration settings.** Source: `pkg/controller/vpcvm/reconciler.go`, `api/v1alpha1/vni_types.go`, `vlanattachment_types.go`, `pkg/vpc/client.go`, the private project notes.
- **Diagram `diagrams/data-path.json`:** the five outbound hops of the first table. The patch ports and VLAN tag are described in that table; no packet capture was taken for this page.
- **Inherited:** the hop table comes from the earlier operator's data-path design; not re-verified on a live cluster in this pass.

The Internet icon is drawn outside the VPC fabric frame: the internet is not part of the VPC, and the floating IP is the VPC resource that does the one-to-one NAT toward it (see the Floating IP row above).
