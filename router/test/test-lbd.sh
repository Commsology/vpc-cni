#!/bin/bash
# Tests for router/bin/gw-lbd and the load balancer parts of gw-status, run
# with stubs for haproxy, nft, ip, arping and ping so they need no root and no
# network.
#
#   router/test/test-lbd.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
BIN=$HERE/../bin
PASS=0
FAIL=0

ok()   { echo "PASS  $1"; PASS=$((PASS + 1)); }
bad()  { echo "FAIL  $1"; FAIL=$((FAIL + 1)); }
check() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else bad "$name"; fi; }
called() { grep -q -- "$1" "$T/calls" 2>/dev/null; }
wait_for() { local n=$(($1 * 10)); shift; while [ "$n" -gt 0 ]; do "$@" >/dev/null 2>&1 && return 0; sleep 0.1; n=$((n - 1)); done; return 1; }

new_env() {
  T=$(mktemp -d)
  export GW_LB_DIR=$T/cm GW_LB_TLS_DIR=$T/tls GW_RUN_DIR=$T/run GW_HAPROXY=$T/haproxy GW_NFT=$T/nft
  export GW_IP=$T/ip GW_ARPING=$T/arping GW_PING=$T/ping GW_LB_EVERY=0.2
  mkdir -p "$GW_LB_DIR" "$GW_LB_TLS_DIR" "$GW_RUN_DIR"
  # Stub haproxy: -c refuses a config that contains BAD; otherwise it is the
  # master, which records its start and each USR2, and exits on TERM.
  cat > "$GW_HAPROXY" <<STUB
#!/bin/bash
if [ "\$1" = -c ]; then grep -q 'maxconn 13' "\$3" && { echo "[ALERT] line 3: bad keyword" >&2; exit 1; }; exit 0; fi
echo "haproxy \$*" >> $T/calls
trap 'echo usr2 >> $T/calls' USR2
trap 'echo haproxy-stopped >> $T/calls; exit 0' TERM
while :; do sleep 0.1; done
STUB
  # Stub nft: records its arguments and what it was fed.
  cat > "$GW_NFT" <<STUB
#!/bin/bash
echo "nft \$*" >> $T/calls
[ "\$*" = "-f -" ] && cat > $T/nft.rules
exit 0
STUB
  printf '#!/bin/bash\necho "ip $*" >> %s/calls\nexit 0\n' "$T" > "$GW_IP"
  printf '#!/bin/bash\necho "arping $*" >> %s/calls\n' "$T" > "$GW_ARPING"
  # Stub ping: fails for any address listed in $T/down.
  printf '#!/bin/bash\nfor a; do last=$a; done\ngrep -qx "$last" %s/down 2>/dev/null && exit 1\nexit 0\n' "$T" > "$GW_PING"
  chmod +x "$GW_HAPROXY" "$GW_NFT" "$GW_IP" "$GW_ARPING" "$GW_PING"
  touch "$T/calls"
}
stop_all() { pkill -f "$T/haproxy" 2>/dev/null; pkill -f "gw-lbd" -U "$(id -u)" 2>/dev/null; sleep 0.3; rm -rf "$T"; }
once() { python3 "$BIN/gw-lbd" --once; }
lbjson() { printf '%s\n' "$1" > "$GW_LB_DIR/lb.json"; }

UDP2='{"vips":[{"iface":"net2","address":"10.1.0.10/32"}],"udp":[{"id":"dns:dns","lb":"dns","pool":"dns","iface":"net2","address":"10.1.0.10","public":false,"port":53,"algorithm":"round_robin","snat":"automap","monitor":{"type":"udp","port":53,"interval":0,"timeout":1,"retries":2},"members":[{"name":"a","address":"10.1.0.20","port":53,"weight":50,"backup":false},{"name":"b","address":"10.1.0.21","port":53,"weight":50,"backup":false},{"name":"spare","address":"10.1.0.30","port":53,"weight":50,"backup":true}]}]}'

echo "== HAProxy"
new_env
printf 'global\n    master-worker\n' > "$GW_LB_DIR/haproxy.cfg"
once
check "starts haproxy on a valid config" wait_for 3 called "haproxy -W -db -f $GW_RUN_DIR/lb/haproxy.cfg"
once
check "an unchanged config starts nothing new" [ "$(grep -c 'haproxy -W' "$T/calls")" = 1 ]
printf 'global\n    master-worker\n    maxconn 10\n' > "$GW_LB_DIR/haproxy.cfg"
once
check "reloads in place" wait_for 3 called usr2
check "a reload starts no second haproxy" [ "$(grep -c 'haproxy -W' "$T/calls")" = 1 ]
printf 'global\n    maxconn 13\n' > "$GW_LB_DIR/haproxy.cfg"
once
check "rejected config keeps the old one" grep -q 'maxconn 10' "$GW_RUN_DIR/lb/haproxy.cfg"
check "rejected config is reported" grep -q 'line 3: bad keyword' "$GW_RUN_DIR/lb/status.json"
printf 'global\n    master-worker\n' > "$GW_LB_DIR/haproxy.cfg"
once
check "a good config again clears the report" python3 -c "import json,sys;assert json.load(open('$GW_RUN_DIR/lb/status.json'))['rejected']==''"
: > "$GW_LB_DIR/haproxy.cfg"
once
check "an empty config stops haproxy" wait_for 3 called haproxy-stopped
stop_all

echo "== only what the operator writes"
new_env
printf 'global\n    master-worker\n' > "$GW_LB_DIR/haproxy.cfg"
once
for bad in '    external-check command /bin/sh' '    insecure-fork-wanted' '    lua-load /tmp/x.lua' \
           '    server a 10.1.0.20:80 check inter 5s fall 2 rise 2 init-addr none' \
           '    bind 10.1.0.1:80 ssl crt /etc/passwd'; do
  printf 'global\n    master-worker\n%s\n' "$bad" > "$GW_LB_DIR/haproxy.cfg"
  once
  check "refused: $bad" sh -c "grep -q 'line not allowed' $GW_RUN_DIR/lb/status.json && ! grep -q 'external\|lua\|fork\|init-addr\|passwd' $GW_RUN_DIR/lb/haproxy.cfg"
done
printf 'global\n    master-worker\nbackend be:web:web\n    server static_0 10.1.0.50:80 check inter 5s fall 2 rise 2\n' > "$GW_LB_DIR/haproxy.cfg"
once
check "a static member's server name is allowed" python3 -c "import json;assert json.load(open('$GW_RUN_DIR/lb/status.json'))['rejected']==''"
for g in "$HERE"/../../pkg/gwlb/testdata/*.golden; do
  cp "$g" "$GW_LB_DIR/haproxy.cfg"
  once
  check "the operator's own $(basename "$g") is allowed" python3 -c "import json;assert json.load(open('$GW_RUN_DIR/lb/status.json'))['rejected']==''"
done
stop_all

new_env
lbjson '{"vips":[{"iface":"eth0","address":"10.1.0.10/32"}],"udp":[]}'
once
check "a VIP on an interface other than netN is refused" sh -c "grep -q 'lb.json' $GW_RUN_DIR/lb/status.json && ! grep -q 'addr replace' $T/calls"
lbjson '{"vips":[],"udp":[{"id":"x","lb":"x","pool":"x","iface":"net2","address":"10.1.0.10; flush ruleset","public":false,"port":53,"algorithm":"round_robin","snat":"automap","monitor":{"type":"udp","port":53,"interval":5,"timeout":2,"retries":2},"members":[]}]}'
once
check "a UDP service with a bad address is refused" sh -c "grep -q 'lb.json' $GW_RUN_DIR/lb/status.json && ! grep -q flush $T/nft.rules 2>/dev/null"
lbjson '{"vips":[],"udp":[]}'
once
check "a good lb.json again clears its report" python3 -c "import json;assert json.load(open('$GW_RUN_DIR/lb/status.json'))['rejected']==''"
stop_all

echo "== VIPs"
new_env
lbjson "$UDP2"
once
check "adds a VIP" called "ip addr replace 10.1.0.10/32 dev net2"
check "announces a new VIP" wait_for 3 called "arping -U -c 3 -I net2 10.1.0.10"
lbjson '{"vips":[],"udp":[]}'
once
check "removes a VIP no longer listed" called "ip addr del 10.1.0.10/32 dev net2"
stop_all

echo "== order and empty pools"
new_env
lbjson "$UDP2"
printf 'global\n    master-worker\nbackend be:web:web\n    mode tcp\n' > "$GW_LB_DIR/haproxy.cfg"
once
check "the VIP is on the interface before HAProxy binds it" sh -c "[ \$(grep -n 'addr replace 10.1.0.10/32' $T/calls | cut -d: -f1 | head -1) -lt \$(grep -n 'haproxy -W' $T/calls | cut -d: -f1 | head -1) ]"
check "a backend with no servers is reported as an empty pool" python3 -c "import json;assert json.load(open('$GW_RUN_DIR/lb/status.json'))['lbs']['web']['pools']['web']==[]"
stop_all
new_env
lbjson '{"vips":[],"udp":[{"id":"dns:dns","lb":"dns","pool":"dns","iface":"net2","address":"10.1.0.10","public":false,"port":53,"algorithm":"round_robin","snat":"automap","monitor":{"type":"udp","port":53,"interval":0,"timeout":1,"retries":2},"members":[]}]}'
once
check "a UDP pool with no members is reported as an empty pool" python3 -c "import json;assert json.load(open('$GW_RUN_DIR/lb/status.json'))['lbs']['dns']['pools']['dns']==[]"
stop_all

echo "== standby, interrupted"
new_env
lbjson "$UDP2"
echo '{}' > "$GW_RUN_DIR/lb/state.json" 2>/dev/null || { mkdir -p "$GW_RUN_DIR/lb"; echo '{}' > "$GW_RUN_DIR/lb/state.json"; }
python3 "$BIN/gw-lbd" >/dev/null 2>&1 &
LBD=$!
wait_for 5 test -f "$GW_RUN_DIR/lb/gw-lbd.pid"
echo '{}' > "$GW_RUN_DIR/lb/state.json"
kill -TERM "$LBD"; wait_for 5 sh -c "! kill -0 $LBD"
check "standby deletes the VIPs lb.json lists, even if the saved state lost them" called "ip addr del 10.1.0.10/32 dev net2"
stop_all

echo "== UDP"
new_env
lbjson "$UDP2"
once
check "udp rules spread over up members by source port, with no numgen or hash module" sh -c "grep -q 'udp sport & 1 map { 0 : 10.1.0.20 . 53, 1 : 10.1.0.21 . 53 }' $T/nft.rules && ! grep -Eq 'numgen|jhash' $T/nft.rules"
check "udp flows are marked" grep -q 'ct mark set 0x4c42' "$T/nft.rules"
check "automap masquerades toward the members" grep -q 'masquerade' "$T/nft.rules"
check "the table is replaced in one file" sh -c "head -2 $T/nft.rules | grep -q 'delete table ip gwlb'"
echo 10.1.0.21 > "$T/down"
once; once
check "a member down for its retries leaves the map" sh -c "grep -q 'dnat ip to 10.1.0.20:53' $T/nft.rules && ! grep -q 10.1.0.21 $T/nft.rules"
check "status reports it faulted" python3 -c "import json;p=json.load(open('$GW_RUN_DIR/lb/status.json'))['lbs']['dns']['pools']['dns'];assert {m['name']:m['health'] for m in p}['b']=='faulted'"
printf '10.1.0.20\n10.1.0.21\n' > "$T/down"
once; once
check "udp backup when none up" sh -c "grep -q 'dnat ip to 10.1.0.30:53' $T/nft.rules"
printf '10.1.0.20\n10.1.0.21\n10.1.0.30\n' > "$T/down"
once; once
check "no member up drops the traffic" grep -q 'ip daddr 10.1.0.10 udp dport 53 drop' "$T/nft.rules"
stop_all

new_env
lbjson "$(printf '%s' "$UDP2" | sed 's/"round_robin"/"source_ip"/; s/"automap"/"transparent"/')"
once
check "source_ip keeps a client on one member by its address" grep -q 'ip saddr & 0.0.0.1 map { 0.0.0.0 : 10.1.0.20 . 53, 0.0.0.1 : 10.1.0.21 . 53 }' "$T/nft.rules"
check "transparent does not masquerade" sh -c "! grep -q masquerade $T/nft.rules"
stop_all

new_env
lbjson "$(printf '%s' "$UDP2" | sed 's/"public":false/"public":true/; s/"iface":"net2","address":"10.1.0.10","public"/"iface":"net1","address":"149.81.1.2","public"/')"
once
check "a public service matches only the floating IP on the uplink" grep -q 'iifname "net1" ip daddr 149.81.1.2 udp dport 53' "$T/nft.rules"
stop_all

echo "== transparent HAProxy"
new_env
printf 'global\n    master-worker\nbackend be:db:web\n    source 0.0.0.0 usesrc clientip\n' > "$GW_LB_DIR/haproxy.cfg"
once
check "transparent adds the return path" sh -c "grep -q 'ip rule add fwmark 0x4c43 lookup 4243' $T/calls && grep -q 'ip route replace local 0.0.0.0/0 dev lo table 4243' $T/calls && grep -q 'socket transparent 1' $T/nft.rules"
stop_all

echo "== standby"
new_env
printf 'global\n    master-worker\n' > "$GW_LB_DIR/haproxy.cfg"
lbjson "$UDP2"
python3 "$BIN/gw-lbd" >/dev/null 2>&1 &
LBD=$!
wait_for 5 called "haproxy -W"
wait_for 5 test -f "$GW_RUN_DIR/lb/status.json"
kill -TERM "$LBD"
wait_for 5 sh -c "! kill -0 $LBD"
check "standby stops haproxy" wait_for 3 called haproxy-stopped
check "standby deletes the udp table" called "nft delete table ip gwlb"
check "standby deletes the VIPs" called "ip addr del 10.1.0.10/32 dev net2"
check "standby leaves no status behind" [ ! -e "$GW_RUN_DIR/lb/status.json" ]
stop_all

echo "== stopped children are collected"
new_env
printf 'global\n    master-worker\n' > "$GW_LB_DIR/haproxy.cfg"
python3 "$BIN/gw-lbd" >/dev/null 2>&1 &
LBD=$!
wait_for 5 called "haproxy -W"
: > "$GW_LB_DIR/haproxy.cfg"
wait_for 5 called haproxy-stopped
sleep 1
check "a stopped HAProxy leaves no zombie" sh -c "! ps -ax -o ppid=,stat= | awk -v p=$LBD '\$1 == p && \$2 ~ /Z/' | grep -q ."
kill -TERM "$LBD"; wait_for 5 sh -c "! kill -0 $LBD"
stop_all

echo "== gw-status"
new_env
export GW_LEASE_DIR=$T/leases
mkdir -p "$GW_RUN_DIR/net2" "$GW_LEASE_DIR" "$GW_RUN_DIR/lb"
printf '1761400000 02:00:00:00:00:01 10.1.0.20 web1 *\n' > "$GW_LEASE_DIR/dnsmasq-net2.leases"
printf '{"rejected":"","lbs":{"web":{"pools":{"web":[]}}}}\n' > "$GW_RUN_DIR/lb/status.json"
out=$("$BIN/gw-status")
check "gw-status includes lb and hosts" python3 -c "import json,sys;d=json.loads(sys.argv[1]);assert 'web' in d['lb']['lbs'];assert d['segments']['net2']['hosts']==[['02:00:00:00:00:01','10.1.0.20']]" "$out"
rm "$GW_RUN_DIR/lb/status.json"
out=$("$BIN/gw-status")
check "gw-status with no load balancer says lb {}" python3 -c "import json,sys;assert json.loads(sys.argv[1])['lb']=={}" "$out"
stop_all

echo "== result: $PASS passed, $FAIL failed"
[ "$FAIL" = 0 ]
