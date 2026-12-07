# Evidence: Connect VMs to IBM Cloud VPC with VPC CNI on ROVS

Grade: cited. The page states the design and routes readers; nothing on it was run for this page. The code and custom resource definitions of this repository win over any inherited prose.

## Statements
- **Operator creates a subnet, a VNI per VM and, in RYO mode, VLAN attachments; a gateway adds an uplink, floating IP, VPC routes and a router pod with NAT, DHCP and firewall.** Source: the private project notes, "Architecture Decisions"; `docs/reference/overview.md`.
- **ROVS mode attaches VNIs through the containers API; RYO calls the VPC API directly.** Source: `docs/reference/dual-cluster-mode.md`; `pkg/rovs/`.
- **Diagram `diagrams/index.json`:** every label comes from the statements above. The VPC public gateway and floating IP are drawn as VPC resources the operator and gateway reach; the arrows show direction of creation or traffic, not a tested path.
- **Gap:** no command appears on the page.
