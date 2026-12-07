FROM quay.io/fedora/fedora-minimal:42@sha256:09a2061e2cfb85ac8e7fa7f2234d0ace6ad4f2b7dfdf0f257c90405e4f07577d
RUN microdnf install -y bash coreutils gawk grep sed iproute iputils conntrack-tools nftables dnsmasq haproxy curl nmap-ncat procps-ng python3 strongswan kmod tcpdump \
    && microdnf clean all \
    && install -d -o root -g root -m 0755 /var/lib/dnsmasq \
    && chown -R root:root /var/lib/dnsmasq
COPY bin/gw-dhcpd bin/gw-health bin/gw-status bin/gw-agent bin/gw-lbd bin/gw-ipsecd /usr/local/bin/
