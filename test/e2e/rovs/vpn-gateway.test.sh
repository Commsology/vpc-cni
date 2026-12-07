#!/bin/bash
# Self-test for vpn-gateway.sh that needs no cluster: it parses, `help` lists the
# steps without any settings, and the certificate helpers make a chain that verifies.
#
#   test/e2e/rovs/vpn-gateway.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
PASSED=0; FAILED=0
ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi; }

expect "vpn-gateway.sh is executable"      test -x "$HERE/vpn-gateway.sh"
expect "vpn-gateway.sh parses"             bash -n "$HERE/vpn-gateway.sh"
expect "vpn-pki.sh parses"                 bash -n "$HERE/vpn-pki.sh"
expect "help exits 0 (every top-level assignment runs under set -u)" sh -c "env -u PROD_ENV -u CTX bash '$HERE/vpn-gateway.sh' help >/dev/null; [ \$? = 0 ]"
expect "help needs no settings"            sh -c "env -u PROD_ENV -u CTX bash '$HERE/vpn-gateway.sh' help"
for s in T20-6 T20-7 T20-8 T20-9 T20_SKIP_PORTS T20_SKIP_CERT T20_SKIP_TRANSLATE T20_SKIP_TRACE; do
  expect "help lists $s"                   sh -c "env -u PROD_ENV bash '$HERE/vpn-gateway.sh' help | grep -q $s"
done
expect "up still needs PROD_ENV"           sh -c "! env -u PROD_ENV bash '$HERE/vpn-gateway.sh' up"

D=$(mktemp -d); trap 'rm -rf "$D"' EXIT

# The wait helpers, with the cluster calls stubbed: their one-line definitions are
# taken from the script, which cannot be sourced (it runs its command at the end).
helpers=$(grep -E '^(pj|pod_of|pod_field|member_has_ipsec|gw_vpn_ok|tunnels_translate)\(\) ' "$HERE/vpn-gateway.sh")
F="$D/stub"; mkdir "$F"
pods() { # <pod> <volumes> <ready> [deleting]: what the stubbed oc prints for one pod
  printf '%s\n' "$2" > "$F/$1.volumes"; printf '%s\n' "$3" > "$F/$1.ready"; printf '%s' "${4:-}" > "$F/$1.deleting"
}
stubbed() { # <command...>: run it with oc and the gateway stubbed
  bash -c "$helpers"'
    NS=ns GW=gw MAP_CIDR=10.254.161.0/24
    k() { local p=$5 f=$7; case $f in *deletionTimestamp*) cat "'"$F"'/$p.deleting";; *volumes*) cat "'"$F"'/$p.volumes";; *Ready*) cat "'"$F"'/$p.ready";; esac; }
    gx() { cat "'"$F"'/tunnels.json"; }
    gw_ok() { true; }
    '"$*"
}
pods vng-gw "gw-ipsec tmp" True; pods vngb-gw "gw-ipsec tmp" True
expect "gw_vpn_ok: both router pods Ready with the IPsec Secret"  stubbed gw_vpn_ok
pods vngb-gw "tmp" True
expect "gw_vpn_ok waits while a router pod lacks the IPsec Secret" stubbed '! gw_vpn_ok'
pods vngb-gw "gw-ipsec" False
expect "gw_vpn_ok waits while a router pod is not Ready"          stubbed '! gw_vpn_ok'
pods vngb-gw "gw-ipsec" True 2026-10-29T10:00:00Z
expect "gw_vpn_ok waits while a router pod is going away"         stubbed '! gw_vpn_ok'
pods vngb-gw "gw-ipsec-x" True
expect "gw_vpn_ok wants the volume gw-ipsec itself"               stubbed '! gw_vpn_ok'
printf '{"tunnels":[{"key":"v/c","translate":[{"local":"10.254.61.0/24","mapped":"10.254.161.0/24"}]}]}' > "$F/tunnels.json"
expect "tunnels_translate on: the mapping is there"               stubbed 'tunnels_translate on'
expect "tunnels_translate off fails while the mapping is there"   stubbed '! tunnels_translate off'
printf '{"tunnels":[{"key":"v/c"}]}' > "$F/tunnels.json"
expect "tunnels_translate off: no mapping"                        stubbed 'tunnels_translate off'
expect "tunnels_translate on fails without the mapping"           stubbed '! tunnels_translate on'
: > "$F/tunnels.json"
expect "tunnels_translate fails when tunnels.json cannot be read" stubbed '! tunnels_translate off'

. "$HERE/vpn-pki.sh"
expect "the CA is made"                    pki_ca "$D"
expect "two leaves are made"               sh -c ". '$HERE/vpn-pki.sh'; pki_leaf '$D' nrt-e2e-vpngw-gw && pki_leaf '$D' nrt-e2e-vpngw-peer"
expect "the gateway certificate verifies against the CA"  openssl verify -CAfile "$D/ca.crt" "$D/nrt-e2e-vpngw-gw.crt"
expect "the peer certificate verifies against the CA"     openssl verify -CAfile "$D/ca.crt" "$D/nrt-e2e-vpngw-peer.crt"
expect "the peer subject is CN=nrt-e2e-vpngw-peer"        sh -c "openssl x509 -in '$D/nrt-e2e-vpngw-peer.crt' -noout -subject -nameopt compat | grep -q 'CN=nrt-e2e-vpngw-peer'"
expect "pki_dn matches the peerID pattern"                sh -c ". '$HERE/vpn-pki.sh'; pki_dn nrt-e2e-vpngw-peer | grep -Eq '^[A-Za-z0-9 .,=@*_:/+-]+\$'"
expect "private keys are mode 600"                        sh -c "[ \"\$(ls -l '$D'/*.key | cut -c1-10 | sort -u)\" = '-rw-------' ]"
expect "a new leaf has a new key"                         sh -c ". '$HERE/vpn-pki.sh'; a=\$(cksum < '$D/nrt-e2e-vpngw-gw.key'); pki_leaf '$D' nrt-e2e-vpngw-gw && [ \"\$a\" != \"\$(cksum < '$D/nrt-e2e-vpngw-gw.key')\" ] && openssl verify -CAfile '$D/ca.crt' '$D/nrt-e2e-vpngw-gw.crt'"
expect "the helpers print no key"                         sh -c ". '$HERE/vpn-pki.sh'; ! { pki_leaf '$D' x; } | grep -q PRIVATE"

# PEER_IN_VPC: down must delete only the subnet this script made, and never the VPC.
sample='[{"id":"s1","name":"example-workers"},{"id":"s2","name":"nrt-e2e-vpngw-peer"}]'
grep -E '^(pj|subnets_to_delete)\(\) ' "$HERE/vpn-gateway.sh" > "$D/h.sh"
printf '%s' "$sample" > "$D/sub.json"
expect "in the main VPC, down deletes only the peer subnet" sh -c "[ \"\$(NAME=nrt-e2e-vpngw PEER_IN_VPC=1 bash -c '. $D/h.sh; subnets_to_delete < $D/sub.json')\" = s2 ]"
expect "in its own peer VPC, down deletes every subnet"     sh -c "[ \"\$(NAME=nrt-e2e-vpngw bash -c '. $D/h.sh; subnets_to_delete < $D/sub.json')\" = 's1 s2' ]"
expect "the VPC delete is skipped in the main VPC"          grep -q '\[ -n "\${PEER_IN_VPC:-}" \] || wait_for 600 ibmcloud is vpc-delete "\$PEER_VPC" -f' "$HERE/vpn-gateway.sh"
echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
