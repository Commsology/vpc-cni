# Evidence: Build ROVS topology variants with the VPC CNI Lite operator

Source: the page's earlier version ("T10a" to "T10e"), run 2026-07-27 on the ROVS beta lab cluster, (OCP 4.21).

## t10a
- **Statement:** gateway `Ready` with `uplinkVNIID=""` and `uplinkAttached=""`; router held `net1 10.71.0.1/24` and `net2 10.72.0.1/24`; zero VNIs and attachments; red to blue ping 4/4; internet from the segment 100% loss. First run of the internal-router mode in either cluster mode.
- **Source:** old Results row T10a.

## t10b
- **Statement:** VNI `172.22.194.197`; Layer2 side `10.76.0.20/24`, generated MAC, no VNI; one default route `via 172.22.194.193 dev enp1s0`; `ping 1.1.1.1` 3/3; `ping 10.76.0.1` 3/3; `google.com` resolved.
- **Source:** old Results row T10b. The YAML (10.73.0.10) and the run (10.76.0.20) use different addresses in the source; the page quotes the run's values as a run.

## t10c
- **Statement:** OVN rejects `topology: Localnet` on a UDN with the quoted message; UDN reconciler's LocalNet path (including the ROVS mode gate from `843e805`) cannot be reached through a real UDN. The old page advises confirming against a newer OVN before removing the gate.
- **Source:** old T10c finding. Not tested on another OVN version.

## t10d
- **Statement:** `subnet-adopted: true`, `cidr` backfilled; deleting the CUDN left the subnet `available`.
- **Source:** old Results row T10d.

## t10e
- **Statement:** guest got `10.75.0.113`, default route via `10.75.0.1`, no cloud-init network data; after the fix `Link 2 (enp1s0): 161.26.0.7 161.26.0.8`.
- **Source:** old Results row T10e and finding. dnsmasq ran with `--port=0` and no `--dhcp-option=6` unless `spec.dhcp.dns.nameservers` was set; fix made option 6 default to the known servers (same shape as the static path before `a155bcd`). The YAML uses `10.74.0.0/24` while the run recorded `10.75.0.113`: different gateways in the source.

## Retracted observation (the "If it fails" first bullet)
An earlier version recorded that the gateway reported a floating IP the VPC had not bound, because the uplink VNI showed `floating_ips: []`. That was a measurement error: the field is not populated in this API view. On a fresh gateway the FIP target pointed at the uplink VNI, egress was sourced from the FIP (`ip=149.81.166.250`) and recreating the router pod did not break it. The earlier egress failure was transient, most likely testing too soon after both the operator and the router pod restarted. The page's "most likely" is softened to "wait and test again".

## Other statements
- T10a needs no IAM grant (c) because it has no containers-API attach: old intro text ("should be").
- No bash output was captured for the tests except as listed above.
