# Router image

The image every VPCNetworkGateway router pod runs, so the pod installs nothing at start-up. Build it with `docker build -t <registry>/rovs-vpc-cni-lite-router:<tag> router/`, push it, and set the chart value `gateway.image` to the pushed image, pinned by digest.

Commands the router script and the metrics exporter call, and the package that provides each: `bash`/`sh` (bash), `sleep`, `cat`, `mv`, `tr`, `echo` (coreutils), `awk` (gawk), `ip` (iproute), `nft` (nftables), `dnsmasq` (dnsmasq), `haproxy` (haproxy, for load balancers: TCP, HTTP and HTTPS; `gw-lbd` runs it), `ncat` (nmap-ncat), `python3` (python3). `curl`, `grep`, `sed` and `procps-ng` are included for debugging. `/var/lib/dnsmasq` is owned by root because the router drops every capability that would let root write into another user's directory.
