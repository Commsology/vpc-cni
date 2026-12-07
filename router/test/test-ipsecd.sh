#!/bin/bash
# Tests for router/bin/gw-ipsecd and the IPsec parts of gw-agent and gw-status,
# run with stubs for swanctl, charon, ip and nft so they need no root and no
# network.
#
#   router/test/test-ipsecd.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
BIN=$HERE/../bin
PASS=0
FAIL=0

ok()   { echo "PASS  $1"; PASS=$((PASS + 1)); }
bad()  { echo "FAIL  $1"; FAIL=$((FAIL + 1)); }
check() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else bad "$name"; fi; }
no() { ! "$@"; }
called() { grep -q -- "$1" "$T/calls" 2>/dev/null; }
count() { grep -c -- "$1" "$T/calls" 2>/dev/null; }
wait_for() { local n=$(($1 * 10)); shift; while [ "$n" -gt 0 ]; do "$@" >/dev/null 2>&1 && return 0; sleep 0.1; n=$((n - 1)); done; return 1; }
status_is() { python3 -c "import json,sys;d=json.load(open('$GW_RUN_DIR/ipsec/status.json'));$1"; }

new_env() {
  T=$(mktemp -d)
  export GW_IPSEC_DIR=$T/cfg GW_RUN_DIR=$T/run GW_SWANCTL=$T/swanctl GW_CHARON=$T/charon GW_NFT=$T/nft GW_IP=$T/ip
  export GW_SWANCTL_DIR=$T/swanctl.d GW_STRONGSWAN_D=$T/strongswan.d GW_STRONGSWAN_RUN=$T/ss-run GW_IPSEC_EVERY=0.2
  mkdir -p "$GW_IPSEC_DIR" "$GW_RUN_DIR" "$T/strongswan.d"
  # Stub charon: records its start and waits.
  cat > "$GW_CHARON" <<STUB
#!/bin/bash
echo "charon" >> $T/calls
trap 'echo charon-stopped >> $T/calls; exit 0' TERM
while :; do sleep 0.1; done
STUB
  # Stub swanctl: records its arguments; --list-sas --raw prints $T/sas.
  cat > "$GW_SWANCTL" <<STUB
#!/bin/bash
echo "swanctl \$*" >> $T/calls
[ "\$1 \$2" = "--list-sas --raw" ] && cat $T/sas 2>/dev/null
[ "\$1 \$2" = "--load-all --clear" ] && ls $GW_SWANCTL_DIR/private > $T/keys-at-load 2>/dev/null
[ "\$1 \$2" = "--load-all --clear" ] && [ -f $T/load-fails ] && { echo "loading failed: parse error" >&2; exit 1; }
exit 0
STUB
  # Stub nft: a table is missing when $T/no-<table> exists.
  cat > "$GW_NFT" <<STUB
#!/bin/bash
echo "nft \$*" >> $T/calls
if [ "\$1 \$2" = "list set" ]; then [ -f $T/no-\$4 ] && exit 1; exit 0; fi
if [ "\$1 \$2" = "list chain" ]; then [ -f $T/no-\$5 ] && exit 1; exit 0; fi
if [ "\$*" = "-f -" ]; then
  [ -f $T/nft-fails ] && { echo "Error: conflicting intervals specified" >&2; exit 1; }
  cat >> $T/nft.rules
fi
exit 0
STUB
  cat > "$GW_IP" <<STUB
#!/bin/bash
echo "ip \$*" >> $T/calls
case "\$*" in "-o link show type xfrm") cat $T/links 2>/dev/null ;; esac
exit 0
STUB
  chmod +x "$GW_CHARON" "$GW_SWANCTL" "$GW_NFT" "$GW_IP"
  touch "$T/calls"
}
stop_all() { pkill -f "$T/charon" 2>/dev/null; pkill -f "gw-ipsecd" -U "$(id -u)" 2>/dev/null; sleep 0.3; rm -rf "$T"; }
once() { python3 "$BIN/gw-ipsecd" --once; }

# conf <id> <peer> <psk>: a connection block and its secret, as the operator writes them.
conn() { printf '    t%s {\n        remote_addrs = %s\n        children {\n            t%s {\n                local_ts = 0.0.0.0/0\n            }\n        }\n    }\n' "$1" "$2" "$1"; }
sec()  { printf '    ike-t%s {\n        id = %s\n        secret = "0s%s"\n    }\n' "$1" "$2" "$3"; }
put_conf() { # <body of connections> <body of secrets>
  printf 'connections {\n%s}\nsecrets {\n%s}\n' "$1" "$2" > "$GW_IPSEC_DIR/swanctl.conf"
}
tunnel() { # <id> <mode> <enabled> <peer networks json> [translate json]
  printf '{"key":"vpn/c%s","name":"t%s","iface":"gwx%s","ifId":%s,"mode":"%s","peerNetworks":%s,"enabled":%s%s}' "$1" "$1" "$1" "$1" "$2" "$4" "$3" "${5:+,\"translate\":$5}"
}
put_tunnels() { printf '{"uplinkGateway":"10.30.0.1","tunnels":[%s]}\n' "$1" > "$GW_IPSEC_DIR/tunnels.json"; }

echo "== charon and swanctl.conf"
new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
once
check "starts charon" wait_for 3 called "^charon"
check "makes the directory charon keeps its sockets in" [ -d "$T/ss-run" ]
check "charon logs to the run directory" grep -q "path = $GW_RUN_DIR/ipsec/charon.log" "$T/strongswan.d/gw-ipsecd.conf"
check "charon names the IKE SA in each line (<tN|id>), which lastError matches on" grep -q "ike_name = yes" "$T/strongswan.d/gw-ipsecd.conf"
check "charon timestamps lines in a format gw-ipsecd parses" grep -q "time_format = %Y-%m-%d %H:%M:%S" "$T/strongswan.d/gw-ipsecd.conf"
check "writes swanctl.conf where swanctl reads it" cmp -s "$GW_IPSEC_DIR/swanctl.conf" "$GW_SWANCTL_DIR/swanctl.conf"
check "swanctl.conf is mode 600" [ "$(stat -c %a "$GW_SWANCTL_DIR/swanctl.conf" 2>/dev/null || stat -f %Lp "$GW_SWANCTL_DIR/swanctl.conf")" = 600 ]
check "loads the config" called "swanctl --load-all --clear"
once
check "an unchanged config loads once" [ "$(count 'load-all')" = 1 ]
check "an unchanged config starts charon once" [ "$(count '^charon$')" = 1 ]
touch "$GW_IPSEC_DIR/swanctl.conf"
once
check "a new mtime alone is no change" [ "$(count 'load-all')" = 1 ]
put_conf "$(conn 1 203.0.113.9)$(conn 2 203.0.113.10)" "$(sec 1 203.0.113.9 AAAA)$(sec 2 203.0.113.10 BBBB)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]'),$(tunnel 2 policy true '["192.168.60.0/24"]')"
once
check "a changed config loads again" [ "$(count 'load-all')" = 2 ]
check "adding a connection ends no SA" [ "$(count 'terminate')" = 0 ]
put_conf "$(conn 1 203.0.113.9)$(conn 2 203.0.113.10)" "$(sec 1 203.0.113.9 CCCC)$(sec 2 203.0.113.10 BBBB)"
once
check "a changed key ends that SA" called "swanctl --terminate --ike t1"
check "an SA is ended with a timeout, so a dead peer cannot hold the pass" called "swanctl --terminate --ike t1 --timeout 2"
check "the SA is ended before the config is loaded" sh -c "[ \$(grep -n 'terminate --ike t1' $T/calls | tail -1 | cut -d: -f1) -lt \$(grep -n 'load-all' $T/calls | tail -1 | cut -d: -f1) ]"
check "a changed key leaves the other SA" [ "$(count 'terminate')" = 1 ]
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 CCCC)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]'),$(tunnel 2 policy false '["192.168.60.0/24"]')"
once
check "a disabled connection's SA is ended" called "swanctl --terminate --ike t2"
put_conf "" ""
put_tunnels ""
once
check "a removed connection's SA is ended before the reload" [ "$(count 'terminate --ike t1')" = 2 ]
stop_all

new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 SECRETPSKTOKEN)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
once
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 SECONDPSKTOKEN)"
once
check "no key text is kept under the run directory" no grep -rqE 'SECRETPSKTOKEN|SECONDPSKTOKEN' "$GW_RUN_DIR"
check "state.json is mode 600" [ "$(stat -c %a "$GW_RUN_DIR/ipsec/state.json" 2>/dev/null || stat -f %Lp "$GW_RUN_DIR/ipsec/state.json")" = 600 ]
check "a changed key is still noticed" called "swanctl --terminate --ike t1"
stop_all

echo "== interfaces and routes"
new_env
put_conf "$(conn 1 203.0.113.9)$(conn 2 203.0.113.10)" "$(sec 1 203.0.113.9 AAAA)$(sec 2 203.0.113.10 BBBB)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]'),$(tunnel 2 policy true '["192.168.60.0/24","192.168.61.0/24"]')"
once
check "route mode makes an XFRM interface" called "ip link add gwx1 type xfrm dev net1 if_id 1"
check "route mode brings it up" called "ip link set gwx1 up"
check "route mode routes the peer network through it" called "ip route replace 192.168.50.0/24 dev gwx1"
check "policy mode routes through the uplink gateway" called "ip route replace 192.168.60.0/24 via 10.30.0.1 dev net1 onlink"
check "policy mode routes every peer network" called "ip route replace 192.168.61.0/24 via 10.30.0.1 dev net1 onlink"
check "policy mode makes no interface" no called "gwx2"
put_tunnels "$(tunnel 1 route false '["192.168.50.0/24"]'),$(tunnel 2 policy true '["192.168.60.0/24"]')"
printf '5: gwx1@net1: <NOARP,UP> mtu 1500\n' > "$T/links"
: > "$T/calls"
once
check "a dropped route-mode tunnel loses its route" called "ip route del 192.168.50.0/24 dev gwx1"
check "a dropped route-mode tunnel loses its interface" called "ip link del gwx1"
check "a dropped policy network loses its route" called "ip route del 192.168.61.0/24 via 10.30.0.1 dev net1"
check "the kept policy route is not deleted" no called "ip route del 192.168.60.0/24"
stop_all

echo "== nft sets"
new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
once
check "fills ipsec_peers in ip nat" grep -q 'add element ip nat ipsec_peers { 192.168.50.0/24 }' "$T/nft.rules"
check "fills ipsec_peers in ip gwroute" grep -q 'add element ip gwroute ipsec_peers { 192.168.50.0/24 }' "$T/nft.rules"
check "the set is flushed first" grep -q 'flush set ip nat ipsec_peers' "$T/nft.rules"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24","10.99.0.0/16"]')"
: > "$T/nft.rules"; : > "$T/calls"
once
check "a new peer network is added" grep -q 'ipsec_peers { 10.99.0.0/16, 192.168.50.0/24 }' "$T/nft.rules"
check "a new peer network restarts nothing" no called "terminate"
touch "$T/no-gwroute"
: > "$T/nft.rules"
once
check "a missing table is skipped" no grep -q gwroute "$T/nft.rules"
check "a missing table does not stop the other" grep -q 'ip nat ipsec_peers' "$T/nft.rules"
check "a missing table is no config error" status_is "assert d['configError']==''"
stop_all

new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24","192.168.50.0/25"]')"
touch "$T/nft-fails"
once
check "an nft failure is reported in configError" status_is "assert 'conflicting intervals' in d['configError']"
rm "$T/nft-fails"
once
check "the report clears when nft accepts the sets" status_is "assert d['configError']==''"
stop_all

echo "== a failed load is retried"
new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
touch "$T/load-fails"
once
check "a refused load is reported" status_is "assert 'parse error' in d['configError']"
once
check "a config whose load failed is loaded again on the next pass" [ "$(count 'load-all')" = 2 ]
rm "$T/load-fails"
once
check "the load that works is the third" [ "$(count 'load-all')" = 3 ]
check "the report clears when the load works" status_is "assert d['configError']==''"
once
check "a loaded config is not loaded again" [ "$(count 'load-all')" = 3 ]
stop_all

echo "== a tunnel is started after a key change, and when it has no SA"
new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
once
check "a new tunnel with no SA is initiated exactly once" [ "$(count 'initiate --child t1')" = 1 ]
printf 'list-sa event {t1 {uniqueid=1 version=2 state=ESTABLISHED established=1 child-sas {t1-1 {name=t1 state=INSTALLED mode=TUNNEL bytes-in=1 bytes-out=1}}}}\n' > "$T/sas"
: > "$T/calls"
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 BBBB)"
once
check "a key-only change: terminate, then load-all, then initiate, in that order" sh -c "grep -E 'terminate --ike t1|load-all|initiate' $T/calls | head -3 | tr '\n' '|' | grep -q '^swanctl --terminate --ike t1 --timeout 2|swanctl --load-all --clear|swanctl --initiate --child t1 --timeout 2|\$'"
stop_all

new_env
put_conf "$(conn 1 203.0.113.9)$(conn 2 203.0.113.10)" "$(sec 1 203.0.113.9 AAAA)$(sec 2 203.0.113.10 BBBB)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]'),$(tunnel 2 route false '["192.168.60.0/24"]')"
python3 "$BIN/gw-ipsecd" &
D=$!
check "an enabled tunnel with no SA gets an initiate" wait_for 5 called "initiate --child t1"
sleep 1.5
check "it gets only one within 10 s" [ "$(count 'initiate --child t1')" = 1 ]
check "a disabled tunnel never gets an initiate" no called "initiate --child t2"
kill -TERM "$D"; wait "$D" 2>/dev/null
stop_all

new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
printf 'list-sa event {t1 {uniqueid=2 version=2 state=CONNECTING local-host=10.30.0.4}}\n' > "$T/sas"
once
: > "$T/calls"
once
check "an SA still connecting gets no safety-net initiate" no called "initiate"
stop_all

# age <name> <seconds>: make the last initiate of a tunnel that much older, as
# if the time had passed.
age() { python3 -c "import json;p='$GW_RUN_DIR/ipsec/state.json';s=json.load(open(p));s['initiated']['$1']-=$2;json.dump(s,open(p,'w'))"; }
IKE_UP_NO_CHILD='list-sa event {t1 {uniqueid=3 version=2 state=ESTABLISHED established=5}}'
IKE_UP_CHILD='list-sa event {t1 {uniqueid=3 version=2 state=ESTABLISHED established=5 child-sas {t1-4 {name=t1 state=INSTALLED mode=TUNNEL bytes-in=1 bytes-out=1}}}}'

new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
printf '%s\n' "$IKE_UP_CHILD" > "$T/sas"
once
age t1 11
: > "$T/calls"
once
check "restart_uses_fresh_initiate: an installed child gets no initiate" no called "initiate"
printf '%s\n' "$IKE_UP_NO_CHILD" > "$T/sas"
once
check "restart_uses_fresh_initiate: an IKE SA with no installed child gets one initiate of its child" [ "$(count 'initiate --child t1')" = 1 ]
printf 'list-sa event {t1 {uniqueid=3 version=2 state=ESTABLISHED established=5 child-sas {t1-4 {name=t1 state=DELETING mode=TUNNEL}}}}\n' > "$T/sas"
age t1 11
: > "$T/calls"
once
check "restart_uses_fresh_initiate: a child that is not installed counts as missing" [ "$(count 'initiate --child t1')" = 1 ]
stop_all

new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
printf '%s\n' "$IKE_UP_NO_CHILD" > "$T/sas"
once
check "no_reinitiate_within_10s: the load starts the tunnel once" [ "$(count 'initiate --child t1')" = 1 ]
once; once
check "no_reinitiate_within_10s: no second initiate while the first is in flight" [ "$(count 'initiate --child t1')" = 1 ]
age t1 5
once
check "no_reinitiate_within_10s: none some seconds later either" [ "$(count 'initiate --child t1')" = 1 ]
printf 'list-sa event {t1 {uniqueid=4 version=2 state=CONNECTING local-host=10.30.0.4}}\n' > "$T/sas"
age t1 60
once
check "no_reinitiate_within_10s: an IKE SA still connecting is left to charon" [ "$(count 'initiate --child t1')" = 1 ]
stop_all

new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
printf '%s\n' "$IKE_UP_CHILD" > "$T/sas"
once
for st in REKEYING INSTALLING REKEYED RETRYING; do
  printf 'list-sa event {t1 {uniqueid=3 version=2 state=ESTABLISHED established=5 child-sas {t1-4 {name=t1 state=%s mode=TUNNEL}}}}\n' "$st" > "$T/sas"
  age t1 60
  : > "$T/calls"
  once
  check "rekeying_child_not_reinitiated: a child in $st counts as present" no called "initiate"
done
stop_all

new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
printf '%s\n' "$IKE_UP_CHILD" > "$T/sas"
once
for tasks in 'tasks-active=[CHILD_CREATE]' 'tasks-queued=[IKE_DPD CHILD_CREATE]' 'tasks-active=[CHILD_REKEY]' 'tasks-queued=[CHILD_REKEY]'; do
  printf 'list-sa event {t1 {uniqueid=3 version=2 state=ESTABLISHED established=5 %s}}\n' "$tasks" > "$T/sas"
  age t1 60
  : > "$T/calls"
  once
  check "child_create_in_flight_not_reinitiated: $tasks gets no initiate" no called "initiate"
done
printf 'list-sa event {t1 {uniqueid=3 version=2 state=ESTABLISHED established=5 tasks-active=[IKE_DPD] tasks-passive=[CHILD_CREATE]}}\n' > "$T/sas"
age t1 60
once
check "child_create_in_flight_not_reinitiated: other active tasks, or a peer's passive one, do not hold the initiate" [ "$(count 'initiate --child t1')" = 1 ]
stop_all

new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
once
age t1 -3600
: > "$T/calls"
once
check "future_initiate_time_counts_as_expired: a time ahead of the clock does not block the initiate" [ "$(count 'initiate --child t1')" = 1 ]
stop_all

new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
once
once; once
check "dead_peer_rate_limited: repeated passes within 10 s give one initiate" [ "$(count 'initiate --child t1')" = 1 ]
age t1 11
once; once
check "dead_peer_rate_limited: after 10 s, exactly one more" [ "$(count 'initiate --child t1')" = 2 ]
stop_all

echo "== address translation"
XL='[{"local":"10.1.0.0/24","mapped":"172.30.0.0/24"}]'
new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]' "$XL")"
once
check "translate_both_ways: the pre chain is flushed and holds the dnat rule" grep -qx 'flush chain ip nat ipsec_xlate_pre' "$T/nft.rules"
check "translate_both_ways: dnat rule" grep -qx 'add rule ip nat ipsec_xlate_pre ip saddr 192.168.50.0/24 ip daddr 172.30.0.0/24 dnat ip prefix to ip daddr map { 172.30.0.0/24 : 10.1.0.0/24 }' "$T/nft.rules"
check "translate_both_ways: the post chain is flushed" grep -qx 'flush chain ip nat ipsec_xlate_post' "$T/nft.rules"
check "translate_both_ways: snat rule" grep -qx 'add rule ip nat ipsec_xlate_post ip saddr 10.1.0.0/24 ip daddr 192.168.50.0/24 snat ip prefix to ip saddr map { 10.1.0.0/24 : 172.30.0.0/24 }' "$T/nft.rules"
check "translate_both_ways: exactly two rules" [ "$(grep -c 'add rule' "$T/nft.rules")" = 2 ]
check "translate_both_ways: no config error" status_is "assert d['configError']==''"
touch "$T/no-ipsec_xlate_pre" "$T/no-ipsec_xlate_post"
: > "$T/nft.rules"
once
check "a missing chain (old pod) is skipped without error" sh -c "! grep -q xlate $T/nft.rules"
check "a missing chain is no config error" status_is "assert d['configError']==''"
stop_all

new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route false '["192.168.50.0/24"]' "$XL")"
once
check "translate_disabled_tunnel_has_no_rules: chains flushed" grep -qx 'flush chain ip nat ipsec_xlate_pre' "$T/nft.rules"
check "translate_disabled_tunnel_has_no_rules: no rules" sh -c "! grep -q 'add rule' $T/nft.rules"
stop_all

new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]' '[{"local":"10.1.0.0/24","mapped":"172.30.0.0/23"}]')"
once
check "translate_bad_entry_refused: configError" status_is "assert 'refused' in d['configError']"
check "translate_bad_entry_refused: nothing applied" sh -c "! grep -q xlate $T/nft.rules && ! grep -q 'load-all' $T/calls"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]' '[{"local":"10.1.0.0/24","mapped":"2001:db8::/24"}]')"
once
check "translate_bad_entry_refused: IPv6 refused" status_is "assert 'refused' in d['configError']"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]' '[{"local":"10.1.0.0/24;x","mapped":"172.30.0.0/24"}]')"
once
check "translate_bad_entry_refused: junk refused" status_is "assert 'refused' in d['configError']"
stop_all

new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]' "$XL")"
python3 "$BIN/gw-ipsecd" &
D=$!
check "the daemon fills the chains" wait_for 3 grep -q 'add rule' "$T/nft.rules"
: > "$T/nft.rules"
kill -TERM "$D"; wait "$D" 2>/dev/null
check "standby_flushes_xlate: both chains flushed" sh -c "grep -qx 'flush chain ip nat ipsec_xlate_pre' $T/nft.rules && grep -qx 'flush chain ip nat ipsec_xlate_post' $T/nft.rules"
check "standby_flushes_xlate: no rule added" sh -c "! grep -q 'add rule' $T/nft.rules"
stop_all

echo "== certificate changes"
# certconn <hash>: a certificate connection as the operator writes it, the key
# file name in a comment inside the block; putkey <hash>: that key file.
certconn() { printf '    t1 {\n        # key t1-%s.key\n        remote_addrs = 203.0.113.9\n        children {\n            t1 {\n                local_ts = 0.0.0.0/0\n            }\n        }\n    }\n' "$1"; }
putkey() { printf 'KEY-%s\n' "$1" > "$GW_IPSEC_DIR/t1-$1.key"; }
mode_of() { stat -c %a "$1" 2>/dev/null || stat -f %Lp "$1"; }
new_env
putkey aaaaaaaaaaaa
printf 'CERT\n' > "$GW_IPSEC_DIR/t1-cccccccccccc.crt"
put_conf "$(certconn aaaaaaaaaaaa)" ""
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
mkdir -p "$GW_SWANCTL_DIR/private"
printf 'OLD\n' > "$GW_SWANCTL_DIR/private/t9-dddddddddddd.key"
printf 'MINE\n' > "$GW_SWANCTL_DIR/private/other.pem"
once
check "cert_key_copied: the key is in swanctl's private folder" cmp -s "$GW_IPSEC_DIR/t1-aaaaaaaaaaaa.key" "$GW_SWANCTL_DIR/private/t1-aaaaaaaaaaaa.key"
check "cert_key_copied: the key is mode 600" [ "$(mode_of "$GW_SWANCTL_DIR/private/t1-aaaaaaaaaaaa.key")" = 600 ]
check "cert_key_copied: the private folder is mode 700" [ "$(mode_of "$GW_SWANCTL_DIR/private")" = 700 ]
check "cert_key_copied: certificates are not copied there" [ ! -e "$GW_SWANCTL_DIR/private/t1-cccccccccccc.crt" ]
check "cert_key_copied: a stale key is removed" [ ! -e "$GW_SWANCTL_DIR/private/t9-dddddddddddd.key" ]
check "cert_key_copied: a file not named like a tunnel key is left" [ -e "$GW_SWANCTL_DIR/private/other.pem" ]
check "cert_key_copied: the key is there before the load" grep -qx t1-aaaaaaaaaaaa.key "$T/keys-at-load"
: > "$T/calls"
rm "$GW_IPSEC_DIR/t1-aaaaaaaaaaaa.key"
putkey bbbbbbbbbbbb
put_conf "$(certconn bbbbbbbbbbbb)" ""
once
check "cert_change_restarts_tunnel: terminated" called "swanctl --terminate --ike t1"
check "cert_change_restarts_tunnel: then initiated" called "swanctl --initiate --child t1"
check "cert_change_restarts_tunnel: terminate comes first" sh -c "grep -E 'terminate|initiate' $T/calls | head -1 | grep -q terminate"
check "cert_change_restarts_tunnel: the new key is copied" cmp -s "$GW_IPSEC_DIR/t1-bbbbbbbbbbbb.key" "$GW_SWANCTL_DIR/private/t1-bbbbbbbbbbbb.key"
check "cert_change_restarts_tunnel: the old key is removed" [ ! -e "$GW_SWANCTL_DIR/private/t1-aaaaaaaaaaaa.key" ]
stop_all

echo "== status"
new_env
put_conf "$(conn 1 203.0.113.9)$(conn 2 203.0.113.10)$(conn 3 203.0.113.11)" "$(sec 1 203.0.113.9 AAAA)$(sec 2 203.0.113.10 BBBB)$(sec 3 203.0.113.11 CCCC)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]'),$(tunnel 2 route false '["192.168.60.0/24"]'),$(tunnel 3 policy true '["192.168.70.0/24"]')"
printf 'list-sa event {t1 {uniqueid=1 version=2 state=ESTABLISHED local-host=10.30.0.4 established=100 child-sas {t1-1 {name=t1 state=INSTALLED mode=TUNNEL bytes-in=1234 bytes-out=5678 local-ts=[0.0.0.0/0] remote-ts=[0.0.0.0/0]}}}}\n' > "$T/sas"
mkdir -p "$GW_RUN_DIR/ipsec"
logline() { printf '%s 05[IKE] <t%s|1> %s\n' "$(python3 -c "import time;print(time.strftime('%Y-%m-%d %H:%M:%S',time.localtime(time.time()+$1)))")" "$2" "$3"; }
{ logline 60 3 "received NO_PROPOSAL_CHOSEN notify error"; logline 60 3 "other line"; } > "$GW_RUN_DIR/ipsec/charon.log"
once
check "an established SA with an installed child is Up" status_is "c=d['connections']['vpn/c1'];assert c['state']=='Up'"
check "Up carries the byte counts" status_is "c=d['connections']['vpn/c1'];assert (c['bytesIn'],c['bytesOut'])==(1234,5678)"
check "Up carries the time it came up (established 100 s ago)" status_is "import calendar,time;t=calendar.timegm(time.strptime(d['connections']['vpn/c1']['since'],'%Y-%m-%dT%H:%M:%SZ'));assert abs(t-(time.time()-100))<5"
check "a disabled tunnel is Disabled" status_is "assert d['connections']['vpn/c2']['state']=='Disabled'"
check "an enabled tunnel with no SA is Down" status_is "assert d['connections']['vpn/c3']['state']=='Down'"
check "Down carries charon's last failure line" status_is "assert 'NO_PROPOSAL_CHOSEN' in d['connections']['vpn/c3']['lastError']"
check "Up has no error" status_is "assert d['connections']['vpn/c1']['lastError']==''"
printf 'list-sa event {t3 {uniqueid=2 version=2 state=CONNECTING local-host=10.30.0.4}}\n' > "$T/sas"
once
check "an SA still connecting is Connecting" status_is "assert d['connections']['vpn/c3']['state']=='Connecting'"
stop_all

echo "== lastError ignores failures from before the last Up"
new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
mkdir -p "$GW_RUN_DIR/ipsec"
logline -3600 1 "received NO_PROPOSAL_CHOSEN notify error" > "$GW_RUN_DIR/ipsec/charon.log"
printf 'list-sa event {t1 {uniqueid=1 version=2 state=ESTABLISHED established=1 child-sas {t1-1 {name=t1 state=INSTALLED mode=TUNNEL bytes-in=1 bytes-out=1}}}}\n' > "$T/sas"
once
check "Up first" status_is "assert d['connections']['vpn/c1']['state']=='Up'"
rm "$T/sas"
once
check "Down after Up does not report the failure from before the Up" status_is "c=d['connections']['vpn/c1'];assert c['state']=='Down' and c['lastError']==''"
logline 60 1 "peer reset the connection, giving up: failed" >> "$GW_RUN_DIR/ipsec/charon.log"
once
check "a failure after the Up is reported" status_is "assert 'giving up' in d['connections']['vpn/c1']['lastError']"
stop_all

echo "== no config yet"
# The Secret mount is optional: the router may start before the Secret exists.
new_env
once
check "no config yet starts no charon" no called "^charon"
check "no config yet is no config error" status_is "assert d['configError']=='' and d['connections']=={}"
once
check "no config yet loads nothing" no called "load-all"
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
once
check "a config that appears is picked up" wait_for 3 called "^charon"
check "a config that appears is loaded" called "swanctl --load-all --clear"
stop_all

echo "== refused config"
for bad in 'include conf.d/*.conf' '        updown = /bin/sh' 'plugins {' '    t1 { updown = /x }' 'x { y = 1 } include a'; do
  new_env
  put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
  put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
  once
  printf 'connections {\n    t1 {\n        remote_addrs = 1.2.3.4\n    }\n%s\n}\n' "$bad" > "$GW_IPSEC_DIR/swanctl.conf"
  once
  check "refused: $bad" status_is "assert 'not allowed' in d['configError']"
  check "the running config stays after: $bad" [ "$(count 'load-all')" = 1 ]
  stop_all
done
new_env
printf 'connections {\n    t1 { updown = /x }\n}\n' > "$GW_IPSEC_DIR/swanctl.conf"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
once
check "a refused first config still writes a status with the reason" status_is "assert 'not allowed' in d['configError']"
check "a refused first config starts nothing" no called "load-all"
stop_all

new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
printf 'connections {\n    t1 {\n        secret = "include updown plugins"\n    }\n}\n' > "$GW_IPSEC_DIR/swanctl.conf"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
once
check "the words in a quoted string are no refusal" status_is "assert d['configError']==''"
stop_all

new_env
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24; reboot"]')"
once
check "a tunnels.json with a bad network is refused" status_is "assert 'refused' in d['configError']"
check "a refused first config changes no route or interface" no grep -qE 'ip (route replace|link add)' "$T/calls"
printf 'x\n' > "$T/load-fails"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
once
check "swanctl refusing the config is reported" status_is "assert 'parse error' in d['configError']"
rm "$T/load-fails"
put_conf "$(conn 1 203.0.113.10)" "$(sec 1 203.0.113.10 AAAA)"
once
check "a good config clears the report" status_is "assert d['configError']==''"
stop_all

new_env
export GW_CHARON_LOG_MAX=1000
put_conf "$(conn 1 203.0.113.9)" "$(sec 1 203.0.113.9 AAAA)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]')"
mkdir -p "$GW_RUN_DIR/ipsec"
head -c 5000 /dev/zero | tr '\0' 'x' > "$GW_RUN_DIR/ipsec/charon.log"
once
check "charon.log is cut down when it passes its limit" [ "$(wc -c < "$GW_RUN_DIR/ipsec/charon.log")" -lt 1000 ]
unset GW_CHARON_LOG_MAX
stop_all

echo "== TERM"
new_env
put_conf "$(conn 1 203.0.113.9)$(conn 2 203.0.113.10)" "$(sec 1 203.0.113.9 AAAA)$(sec 2 203.0.113.10 BBBB)"
put_tunnels "$(tunnel 1 route true '["192.168.50.0/24"]'),$(tunnel 2 policy true '["192.168.60.0/24"]')"
printf '5: gwx1@net1: <NOARP,UP> mtu 1500\n' > "$T/links"
python3 "$BIN/gw-ipsecd" &
D=$!
check "the daemon writes its pid file" wait_for 3 [ -s "$GW_RUN_DIR/ipsec/gw-ipsecd.pid" ]
check "the daemon writes a status" wait_for 3 [ -s "$GW_RUN_DIR/ipsec/status.json" ]
: > "$T/calls"; : > "$T/nft.rules"
kill -TERM "$D"; wait "$D" 2>/dev/null
check "TERM ends every SA" sh -c "grep -q 'terminate --ike t1' $T/calls && grep -q 'terminate --ike t2' $T/calls"
check "TERM ends the SAs without waiting for the peer" called "terminate --ike t1 --force"
check "TERM stops charon" wait_for 3 called charon-stopped
check "TERM deletes the interface" called "ip link del gwx1"
check "TERM deletes the routes" sh -c "grep -q 'ip route del 192.168.50.0/24 dev gwx1' $T/calls && grep -q 'ip route del 192.168.60.0/24 via 10.30.0.1 dev net1' $T/calls"
check "TERM empties both sets" sh -c "grep -q 'flush set ip nat ipsec_peers' $T/nft.rules && grep -q 'flush set ip gwroute ipsec_peers' $T/nft.rules && ! grep -q 'add element' $T/nft.rules"
check "TERM removes status.json" [ ! -e "$GW_RUN_DIR/ipsec/status.json" ]
check "TERM removes the pid file" [ ! -e "$GW_RUN_DIR/ipsec/gw-ipsecd.pid" ]
stop_all

new_env
cat > "$T/mem.py" <<PY
import importlib.machinery, importlib.util, json, os
loader = importlib.machinery.SourceFileLoader("ipsecd", "$BIN/gw-ipsecd")
spec = importlib.util.spec_from_loader("ipsecd", loader)
m = importlib.util.module_from_spec(spec); loader.exec_module(m)
os.makedirs(m.RUN, exist_ok=True)
doc = json.loads('{"uplinkGateway":"10.30.0.1","tunnels":[{"key":"v/c","name":"t7","iface":"gwx7","ifId":7,"mode":"route","peerNetworks":["192.168.70.0/24"],"enabled":true}]}')
m.apply_net(m.mem, doc)   # a pass that ended before it saved state.json
try:
    m.stop()
except SystemExit:
    pass
PY
python3 -I "$T/mem.py"
check "TERM cleans what an unfinished pass added" sh -c "grep -q 'ip route del 192.168.70.0/24 dev gwx7' $T/calls && grep -q 'ip link del gwx7' $T/calls"
stop_all

echo "== gw-status"
new_env
export GW_RUN_DIR=$T/run
mkdir -p "$GW_RUN_DIR/ipsec"
check "gw-status has an empty ipsec section when nothing runs" sh -c "$BIN/gw-status | python3 -c 'import json,sys;assert json.load(sys.stdin)[\"ipsec\"]=={}'"
printf '{"connections":{"vpn/c1":{"state":"Up"}}}\n' > "$GW_RUN_DIR/ipsec/status.json"
check "gw-status passes status.json through" sh -c "$BIN/gw-status | python3 -c 'import json,sys;assert json.load(sys.stdin)[\"ipsec\"][\"connections\"][\"vpn/c1\"][\"state\"]==\"Up\"'"
stop_all

echo
echo "$PASS passed, $FAIL failed"
[ "$FAIL" = 0 ]
