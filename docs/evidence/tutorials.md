# Evidence: Choose VPC CNI tutorials for your cluster mode

Grade: cited. The page states the design and routes readers; nothing on it was run for this page. The code and custom resource definitions of this repository win over any inherited prose.

## Statements
- **`CLUSTER_MODE` in the config map is `rovs` or `unmanaged`; a ROVS cluster has NNCPs `br-eth1` and `vpc-vlans`.** Source: the page before this pass, steps 1 and 2; `deploy/helm/rovs-vpc-cni-lite`. The two commands were not re-run for this pass.
- **The RYO tutorials are harmful on ROVS (NNCP claims `eth1`, shared mapping re-pointed).** Source: the page before this pass, and `docs/tutorials/ryo/README.md`.
- **Diagram `diagrams/tutorials-README.json`:** drawn from Table 1 and the paragraph after it. The bridge icon stands for the `vpc-vlans` physical network (closest generic icon).
- **Gap:** the tutorial list is the nav order of the site, not a tested sequence.
