# Evidence: Expose a ROVS VM with a floating IP and a security group

Source: the page's earlier version ("T9"), run 2026-07-27 on the ROVS beta lab cluster, no operator fixes needed.

## sg-one-target
- **Statement:** the group had exactly 1 target, `nrt-phase2-vm-vpcnet`, a `virtual_network_interface`; VM IP `172.22.194.7`.
- **Source:** old Results rows "SG scoped to exactly one MAC" and "FIP on VM VNI".

## inbound-and-sg
- **Statement:** `curl http://203.0.113.71:443/index.html` from the internet returned `nrt-t9 marker`; port 8080 timed out after 12 s; port 22 timed out while the guest showed `LISTEN 0.0.0.0:22` and `LISTEN 0.0.0.0:443`.
- **Source:** old Results table.

## fip-released
- **Statement:** deleting the vvm released the floating IP with the VNI.
- **Source:** old Results row.

## Gap: MultiNetworkPolicy (removed from the page)
Old Step 4 was skipped in the run: `useMultiNetworkPolicy=false` and the `multi-networkpolicies` CRD was absent; enabling it restarts every OVN pod cluster-wide and needed agreement on a shared cluster. It is not on the page because it is untested. Untested text, kept here for the next run:
```yaml
apiVersion: k8s.cni.cncf.io/v1beta1
kind: MultiNetworkPolicy
metadata:
  name: nrt-t9-deny-icmp
  namespace: nrt-phase2
  annotations:
    k8s.v1.cni.cncf.io/policy-for: nrt-phase2/nrt-phase2-vlan310
spec:
  podSelector: {}
  policyTypes: ["Ingress"]
  ingress:
    - ports:
        - protocol: TCP
          port: 443
```
Expected: on-segment ICMP to the VM stops while `curl $FIP:443` still works; the `policy-for` annotation must name the CUDN's NAD. Prerequisite: `oc get network.operator cluster -o jsonpath='{.spec.useMultiNetworkPolicy}'` is `true`.

## Other statements
- Infra NAT on for VM VNIs ("the vvm path sets this deliberately"): old intro.
- Port 22 blocked from everywhere including in-cluster: old "Note on access".
- **Source contradiction:** old Step 2 says `virtctl ssh` works "because this VM has a VPC-routable address", while the old "Note on access" says the dedicated group blocks port 22 and `virtctl ssh` stops working. The page follows the note and leaves the access route to the reader (guest agent or a temporary rule).
- The old "Why this matters next to T7" section and its correction are dropped; its facts are in the evidence of 05-gateway-ingress-par.
