# Evidence: Choose ROVS or RYO mode for the VPC CNI operator

Grade: cited. The page states the design and routes readers; nothing on it was run for this page. The code and custom resource definitions of this repository win over any inherited prose.

## Statements
- **Mode table, containers API calls, finalizers.** Source: `pkg/rovs/`, the reconcilers in `pkg/controller/`, `deploy/helm/rovs-vpc-cni-lite/values.yaml`.
- **Diagram `diagrams/dual-cluster-mode.json`:** the two mode sections. Icons are generic (BareMetal, IBMContainers).
- **Gap:** the IAM roles row is taken from the earlier page and was not re-checked.

## Page changes of 6 December 2026
- The IAM roles row no longer cites "the earlier page". The ROVS cell now follows `00-prerequisites.md` step 3, which lists the three grants with their error texts and says `IP Spoofing Operator` does not cover virtual network interfaces. The RYO cell states that the RYO tutorials list no roles, and that the same VPC calls need the same VPC permissions. Gap: the RYO permissions were not tested; run one RYO tutorial with a service ID that holds only those grants.
- The source line that named the private project notes was replaced by `pkg/rovs/client.go`.
