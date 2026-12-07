# Evidence: Route inbound traffic to a ROVS VM with a PAR

Source: the page's earlier version ("T7"), run 2026-07-27 and 2026-07-28 on the ROVS beta lab cluster, (zone eu-de-3). The first run (07-27) concluded that PAR ingress was impossible on ROVS. That was wrong: the operator never set `EnableInfrastructureNat`, the VPC API defaulted it to true, and fixed in `ff48766` with the SNAT fix `5ce5d10`. The first investigation ruled out firewall, security group, OVN port security and IP spoofing but never inspected the uplink VNI settings; setting `allow_ip_spoofing=true` had succeeded, which the API permits only with infrastructure NAT on.

## sg-and-egress
- **Statement:** security group `nrt-t7-uplink-sg` attached to exactly the uplink VNI with inbound tcp 443 from 0.0.0.0/0 and outbound all; L2 segment egress exited as the gateway FIP (`149.81.161.160`) once SNAT stopped masquerading.
- **Source:** old Results rows "SG scoped to one VNI" and "Egress with infra NAT disabled"; finding 4.
- **Firewall facts:** finding 1 (the generator emitted `iifname "uplink"`; Multus names the uplink `net1`; fixed); finding 2 (ingress-only list dropped new outbound; resolved 2026-08-01 with a default `oifname "net1" counter accept` when no egress rule; any egress rule suppresses it).
- **SNAT order:** floating IP, then PAR base address, then masquerade (`5ce5d10`). Router test with infra NAT off: PAR address and FIP as `--interface` source worked; private address timed out.

## par-created
- **Statement:** PAR `198.51.100.104/29` stable, bound to VPC and zone eu-de-3; ingress routing table with `route_internet_ingress: true` and a deliver route to `172.22.194.6`.
- **Source:** old Results row 1.

## par-port-security
- **Statement:** pod uplink annotation `ips: ["172.22.194.6/26","198.51.100.104/29"]`.
- **Source:** old Results row 2. Needed operator fix `248a849` (without PAR/FIP in the pod's uplink `ips`, tcpdump saw zero inbound packets on SNO1).

## par-inbound
- **Statement:** `ping 198.51.100.192` from the internet 4/4, about 36 ms; TCP 443 reset after 37 ms; 8 packets at the router's raw prerouting (`iifname "net1" ip daddr 198.51.100.192/28 counter packets 8 bytes 568`); before the fix 0.
- **Source:** old Results row "Inbound via PAR" and finding 3 proof block.
- **Gap, not run:** the marker-page `curl`, the SG negative on port 8080 and the firewall negative on port 22 against a scoped security group. The fix was verified with an allow-all SG. The page tells the reader what each result means and states only the measured ping and reset.
- **Source contradiction:** the YAML asks for a `/29`, but the router counter in the proof block shows a `/28` destination and the ping used `.192`, in another run with another PAR than `198.51.100.104/29`. The page quotes the measured values as separate figures and does not tie them to one PAR.

## par-release
- **Statement:** deleting the gateway released the PAR, its ingress routing table and the uplink VNI; no PAR of the gateway remained.
- **Source:** old Results row "PAR released on delete".

## Other statements
- Infrastructure NAT trap (changing the flag on an attached VNI kills the uplink; a VNI created with false works): finding 3 "A trap when re-testing".
- API rejects spoofing once infra NAT is off: finding 3 and the private project notes ("VNI settings").
- Step 4 server command: old Step 4, unchanged (`/var/www-index.html`, port 443).
- The "If it fails" bullets: findings 1 to 4, commit hashes replaced by "an operator version that ...".
- The note that a PAR makes `floatingIP.enabled` unnecessary: old note after the YAML. Whether egress works with a PAR and no FIP was recorded in Finding 4 as working (egress as PAR address).
- Prefix lengths 28 to 32: old YAML comment.

## Measured figures and the range
- The page now says the ping and counter figures came from a run with a `/28` range, not the `/29` in the YAML.
