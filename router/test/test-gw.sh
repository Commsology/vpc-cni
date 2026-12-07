#!/bin/bash
# Tests for router/bin/gw-dhcpd and router/bin/gw-health, run with stubs for
# dnsmasq, ss and ip so they need no root and no network.
#
#   router/test/test-gw.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
BIN=$HERE/../bin
PASS=0
FAIL=0

ok()   { echo "PASS  $1"; PASS=$((PASS + 1)); }
bad()  { echo "FAIL  $1"; FAIL=$((FAIL + 1)); }
check() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else bad "$name"; fi; }

new_env() {
  T=$(mktemp -d)
  export GW_CM_DIR=$T/cm GW_RUN_DIR=$T/run GW_DNSMASQ=$T/dnsmasq GW_HASH_EVERY=1
  mkdir -p "$GW_CM_DIR" "$GW_RUN_DIR"
  printf 'interface=net2\n' > "$GW_CM_DIR/net2.conf"
  printf 'aa:bb:cc:dd:ee:01,10.1.0.50,vm1\n' > "$GW_CM_DIR/net2.hosts"
  # Stub dnsmasq: --test fails when the config contains BAD; otherwise it
  # records its start and each SIGHUP, then waits.
  cat > "$GW_DNSMASQ" <<EOF
#!/bin/bash
conf=
for a in "\$@"; do case \$a in --conf-file=*) conf=\${a#--conf-file=};; esac; done
for a in "\$@"; do [ "\$a" = --test ] && { grep -q BAD "\$conf" && exit 1; exit 0; }; done
echo start >> $T/starts
trap 'echo hup >> $T/hups' HUP
while :; do sleep 0.2; done
EOF
  chmod +x "$GW_DNSMASQ"
}

wait_for() { # <seconds> <command...>
  local n=$(($1 * 10)); shift
  while [ "$n" -gt 0 ]; do "$@" >/dev/null 2>&1 && return 0; sleep 0.1; n=$((n - 1)); done
  return 1
}
count() { [ -f "$1" ] && wc -l < "$1" | tr -d ' ' || echo 0; }
starts_at_least() { [ "$(count "$T/starts")" -ge "$1" ]; }
hups_at_least()   { [ "$(count "$T/hups")" -ge "$1" ]; }

stop_all() { [ -f "$GW_RUN_DIR/net2/supervisor.pid" ] && kill "$(cat "$GW_RUN_DIR/net2/supervisor.pid")" 2>/dev/null; pkill -f "$T/dnsmasq" 2>/dev/null; sleep 0.3; rm -r "$T"; }

# --- supervisor -------------------------------------------------------------

new_env
"$BIN/gw-dhcpd" net2 >/dev/null 2>&1 &
check "supervisor starts dnsmasq" wait_for 5 starts_at_least 1
CHILD=$(cat "$GW_RUN_DIR/net2/dnsmasq.child" 2>/dev/null)
check "supervisor copies the hosts file into hosts.d" grep -q vm1 "$GW_RUN_DIR/net2/hosts.d/hosts"
kill "$CHILD" 2>/dev/null
check "supervisor restarts a killed dnsmasq" wait_for 8 starts_at_least 2
check "supervisor logs the restart" wait_for 3 test -s "$GW_RUN_DIR/net2/restarts.log"

printf 'aa:bb:cc:dd:ee:02,10.1.0.51,vm2\n' > "$GW_CM_DIR/net2.hosts"
check "supervisor sends SIGHUP when the hosts file changes" wait_for 8 hups_at_least 1
check "supervisor syncs the new hosts file" wait_for 3 grep -q vm2 "$GW_RUN_DIR/net2/hosts.d/hosts"
printf 'tag:bx,option:router,10.1.0.254\n' > "$GW_CM_DIR/net2.opts"
check "supervisor syncs the per-client options file" wait_for 8 grep -q 10.1.0.254 "$GW_RUN_DIR/net2/opts.d/opts"
H=$(count "$T/hups")
printf '10.1.0.52 vm3\n' > "$GW_CM_DIR/net2.dns"
check "supervisor syncs the bound names file" wait_for 8 grep -q vm3 "$GW_RUN_DIR/net2/dns.d/hosts"
check "supervisor sends SIGHUP when the bound names change" wait_for 3 hups_at_least $((H + 1))
# The names file is served to DNS as is, so only "IPv4 label" lines get in.
printf '10.1.0.52 vm3\n10.1.0.53 gateway.example.com\n' > "$GW_CM_DIR/net2.dns"
sleep 3
check "supervisor refuses a names file the operator would not write" bash -c "! grep -q gateway '$GW_RUN_DIR/net2/dns.d/hosts' && grep -q vm3 '$GW_RUN_DIR/net2/dns.d/hosts'"

S=$(count "$T/starts")
printf 'BAD option\n' > "$GW_CM_DIR/net2.conf"
check "supervisor records a rejected config" wait_for 8 test -s "$GW_RUN_DIR/net2/conf-rejected"
sleep 1
[ "$(count "$T/starts")" = "$S" ] && ok "supervisor keeps the old dnsmasq after a rejected config" || bad "supervisor keeps the old dnsmasq after a rejected config"

printf 'interface=net2\nport=0\n' > "$GW_CM_DIR/net2.conf"
check "supervisor restarts dnsmasq on a good new config" wait_for 8 starts_at_least $((S + 1))
check "supervisor clears the rejection" wait_for 3 test ! -e "$GW_RUN_DIR/net2/conf-rejected"
stop_all

# --- supervisor: only the directives the operator writes ---------------------
# Namespace editors can write the ConfigMap. A directive such as dhcp-script
# would run a program in the router, so the supervisor accepts nothing else.

GOOD_CONF='interface=net2
listen-address=10.1.0.1
bind-interfaces
user=root
no-resolv
log-dhcp
dhcp-leasefile=/var/lib/dnsmasq/dnsmasq-net2.leases
dhcp-range=10.1.0.10,10.1.0.254,12h
dhcp-hostsdir=/run/gw/net2/hosts.d
dhcp-optsdir=/run/gw/net2/opts.d
addn-hosts=/run/gw/net2/dns.d
dhcp-option=6,10.1.0.1
dhcp-option=119,a.example.com
domain=lab.internal
expand-hosts
server=9.9.9.9
server=/corp.example.com/10.1.0.53
local=/lab.internal/
dhcp-ignore-names
dhcp-relay=10.1.0.1,10.2.0.5,net2
dhcp-option=121,10.2.0.0/24,10.1.0.254
cache-size=1000'

new_env
printf '%s\n' "$GOOD_CONF" > "$GW_CM_DIR/net2.conf"
"$BIN/gw-dhcpd" net2 >/dev/null 2>&1 &
check "supervisor accepts every directive the operator writes" wait_for 5 starts_at_least 1
S=$(count "$T/starts")
for bad in 'dhcp-script=/bin/sh' 'dhcp-luascript=/x' 'conf-file=/etc/passwd' 'conf-dir=/tmp' 'addn-hosts=/etc/shadow' 'addn-hosts=/run/gw/net3/dns.d' \
           'dhcp-leasefile=/etc/cron.d/x' 'dhcp-hostsdir=/etc' 'dhcp-optsdir=/' 'log-facility=/etc/x' 'pid-file=/etc/x' 'tftp-root=/' 'user=nobody' 'INTERFACE=net9' 'dhcp-relay=10.1.0.1,10.2.0.5;id' 'dhcp-relay=x,y'; do
  printf '%s\n%s\n' "$GOOD_CONF" "$bad" > "$GW_CM_DIR/net2.conf"
  rm -f "$GW_RUN_DIR/net2/conf-rejected"
  if wait_for 6 test -s "$GW_RUN_DIR/net2/conf-rejected"; then ok "supervisor rejects: $bad"; else bad "supervisor rejects: $bad"; fi
done
# A line longer than dnsmasq reads in one piece could be split by dnsmasq into
# two directives while the check saw one allowed line. Refuse long lines.
LONG=$(awk 'BEGIN{printf "dhcp-option=6"; for(i=0;i<120;i++) printf ",10.1.0.1"}')
printf '%s\n%s\n' "$GOOD_CONF" "$LONG" > "$GW_CM_DIR/net2.conf"
rm -f "$GW_RUN_DIR/net2/conf-rejected"
if wait_for 6 test -s "$GW_RUN_DIR/net2/conf-rejected"; then ok "supervisor rejects a line longer than 900 characters"; else bad "supervisor rejects a line longer than 900 characters"; fi
[ "$(count "$T/starts")" = "$S" ] && ok "a rejected config never restarts dnsmasq" || bad "a rejected config never restarts dnsmasq"
stop_all

# --- supervisor: a config that comes and goes -------------------------------

new_env
unlink "$GW_CM_DIR/net2.conf"
"$BIN/gw-dhcpd" net2 >/dev/null 2>&1 &
sleep 2
[ "$(count "$T/starts")" = 0 ] && ok "supervisor idles without a config file" || bad "supervisor idles without a config file"
printf 'interface=net2\n' > "$GW_CM_DIR/net2.conf"
check "supervisor starts dnsmasq when the config appears" wait_for 8 starts_at_least 1
CHILD=$(cat "$GW_RUN_DIR/net2/dnsmasq.child" 2>/dev/null)
unlink "$GW_CM_DIR/net2.conf"
check "supervisor stops dnsmasq when the config disappears" wait_for 8 bash -c "! kill -0 $CHILD 2>/dev/null"
sleep 2
[ "$(count "$T/starts")" = 1 ] && ok "supervisor does not restart dnsmasq it stopped" || bad "supervisor does not restart dnsmasq it stopped"
printf 'interface=net2\n' > "$GW_CM_DIR/net2.conf"
check "supervisor starts dnsmasq again when the config returns" wait_for 8 starts_at_least 2
stop_all

# --- supervisor: state from an earlier container -----------------------------
# gw-run is an emptyDir: it outlives a container restart. The new supervisor
# must not inherit the old restart count or the old running config.

new_env
mkdir -p "$GW_RUN_DIR/net2"
NOW=$(date +%s)
for _ in 1 2 3 4 5 6 7 8 9 10; do echo "$NOW" >> "$GW_RUN_DIR/net2/restarts.log"; done
printf 'interface=net2\ndhcp-range=10.1.0.10,10.1.0.254,12h\n' > "$GW_RUN_DIR/net2/dnsmasq.conf"
printf 'BAD option\n' > "$GW_CM_DIR/net2.conf"
"$BIN/gw-dhcpd" net2 >/dev/null 2>&1 &
check "supervisor records the rejected config at start" wait_for 5 test -s "$GW_RUN_DIR/net2/conf-rejected"
[ "$(count "$GW_RUN_DIR/net2/restarts.log")" = 0 ] && ok "supervisor resets the restart log at start" || bad "supervisor resets the restart log at start"
[ ! -e "$GW_RUN_DIR/net2/dnsmasq.conf" ] && ok "supervisor drops the old container's running config" || bad "supervisor drops the old container's running config"

# The segment's config disappears: nothing runs, so nothing is rejected and
# there is no running config.
unlink "$GW_CM_DIR/net2.conf"
check "supervisor clears a rejection when the config disappears" wait_for 8 test ! -e "$GW_RUN_DIR/net2/conf-rejected"
printf 'interface=net2\n' > "$GW_CM_DIR/net2.conf"
check "supervisor installs the returning config" wait_for 8 test -s "$GW_RUN_DIR/net2/dnsmasq.conf"
unlink "$GW_CM_DIR/net2.conf"
check "supervisor removes the running config when the config disappears" wait_for 8 test ! -e "$GW_RUN_DIR/net2/dnsmasq.conf"
stop_all

# --- health -----------------------------------------------------------------

health_env() {
  new_env
  mkdir -p "$GW_RUN_DIR/net2"
  echo $$ > "$GW_RUN_DIR/net2/supervisor.pid"
  : > "$GW_RUN_DIR/net2/restarts.log"
  export GW_PROC_FWD=$T/ip_forward GW_IP=$T/ip GW_SS=$T/ss GW_NFT=$T/nft
  echo 1 > "$GW_PROC_FWD"
  printf '#!/bin/bash\ncase "$*" in\n *"link show net2"*) echo "3: net2: <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 1400";;\n *"addr show dev net2"*) echo "3: net2 inet 10.1.0.1/24 scope global net2";;\nesac\n' > "$GW_IP"
  printf '#!/bin/bash\ncase "$*" in\n *-lun*) echo "UNCONN 0 0 0.0.0.0%%net2:67 0.0.0.0:*"; echo "UNCONN 0 0 10.1.0.1:53 0.0.0.0:*";;\n *-ltn*) echo "LISTEN 0 32 10.1.0.1:53 0.0.0.0:*";;\nesac\n' > "$GW_SS"
  printf '#!/bin/bash\nexit 0\n' > "$GW_NFT"
  chmod +x "$GW_IP" "$GW_SS" "$GW_NFT"
  export GW_IFACES="net2=10.1.0.1"
  export GW_NFT_TABLES="nat"
  # DHCP and DNS are expected when the config dnsmasq runs says so.
  printf 'interface=net2\ndhcp-range=10.1.0.10,10.1.0.254,12h\nserver=9.9.9.9\n' > "$GW_RUN_DIR/net2/dnsmasq.conf"
}

health_env
check "ready passes when everything is up" "$BIN/gw-health" --ready
check "live passes with a live supervisor and no restarts" "$BIN/gw-health" --live

printf '#!/bin/bash\ncase "$*" in\n *-lun*) echo "UNCONN 0 0 10.1.0.1:53 0.0.0.0:*";; *-ltn*) echo "LISTEN 0 32 10.1.0.1:53 0.0.0.0:*";; esac\n' > "$GW_SS"
check "ready fails when UDP 67 is unbound" bash -c "! '$BIN/gw-health' --ready"

printf '#!/bin/bash\ncase "$*" in\n *-lun*) echo "UNCONN 0 0 0.0.0.0%%net2:67 0.0.0.0:*";; esac\n' > "$GW_SS"
check "ready fails when DNS port 53 is unbound" bash -c "! '$BIN/gw-health' --ready"

printf 'interface=net2\nport=0\ndhcp-range=10.1.0.10,10.1.0.254,12h\n' > "$GW_RUN_DIR/net2/dnsmasq.conf"
printf '#!/bin/bash\ncase "$*" in\n *-lun*) echo "UNCONN 0 0 0.0.0.0%%net2:67 0.0.0.0:*";; esac\n' > "$GW_SS"
check "ready ignores port 53 when the config turns DNS off" "$BIN/gw-health" --ready

printf 'interface=net2\nserver=9.9.9.9\n' > "$GW_RUN_DIR/net2/dnsmasq.conf"
printf '#!/bin/bash\ncase "$*" in\n *-lun*) echo "UNCONN 0 0 10.1.0.1:53 0.0.0.0:*";; *-ltn*) echo "LISTEN 0 32 10.1.0.1:53 0.0.0.0:*";; esac\n' > "$GW_SS"
check "ready ignores port 67 when the config has no DHCP" "$BIN/gw-health" --ready

unlink "$GW_RUN_DIR/net2/dnsmasq.conf"
printf '#!/bin/bash\n' > "$GW_SS"
check "ready asks nothing of dnsmasq when the segment has no config" "$BIN/gw-health" --ready
printf 'interface=net2\ndhcp-range=10.1.0.10,10.1.0.254,12h\nserver=9.9.9.9\n' > "$GW_RUN_DIR/net2/dnsmasq.conf"
printf '#!/bin/bash\ncase "$*" in\n *-lun*) echo "UNCONN 0 0 0.0.0.0%%net2:67 0.0.0.0:*"; echo "UNCONN 0 0 10.1.0.1:53 0.0.0.0:*";; *-ltn*) echo "LISTEN 0 32 10.1.0.1:53 0.0.0.0:*";; esac\n' > "$GW_SS"

# A rejected update leaves the old dnsmasq running. Readiness must follow the
# config dnsmasq runs, not the ConfigMap copy it refused.
printf 'interface=net2\nport=0\n' > "$GW_RUN_DIR/net2/dnsmasq.conf"
printf 'interface=net2\ndhcp-range=10.1.0.10,10.1.0.254,12h\nserver=9.9.9.9\n' > "$GW_CM_DIR/net2.conf"
printf '#!/bin/bash\n' > "$GW_SS"
check "ready follows the running config, not a refused ConfigMap copy" "$BIN/gw-health" --ready
printf 'interface=net2\ndhcp-range=10.1.0.10,10.1.0.254,12h\nserver=9.9.9.9\n' > "$GW_RUN_DIR/net2/dnsmasq.conf"
printf '#!/bin/bash\ncase "$*" in\n *-lun*) echo "UNCONN 0 0 0.0.0.0%%net2:67 0.0.0.0:*"; echo "UNCONN 0 0 10.1.0.1:53 0.0.0.0:*";; *-ltn*) echo "LISTEN 0 32 10.1.0.1:53 0.0.0.0:*";; esac\n' > "$GW_SS"

echo 0 > "$GW_PROC_FWD"
check "ready fails when ip_forward is 0" bash -c "! '$BIN/gw-health' --ready"
echo 1 > "$GW_PROC_FWD"

printf '#!/bin/bash\nexit 1\n' > "$GW_NFT"
check "ready fails when an nft table is missing" bash -c "! '$BIN/gw-health' --ready"
printf '#!/bin/bash\nexit 0\n' > "$GW_NFT"

NOW=$(date +%s)
for _ in 1 2 3 4 5; do echo $((NOW - 10)) >> "$GW_RUN_DIR/net2/restarts.log"; done
check "live passes at 5 restarts in 5 minutes" "$BIN/gw-health" --live
echo $((NOW - 10)) >> "$GW_RUN_DIR/net2/restarts.log"
check "live fails at 6 restarts in 5 minutes" bash -c "! '$BIN/gw-health' --live"

: > "$GW_RUN_DIR/net2/restarts.log"
for _ in 1 2 3 4 5 6 7 8; do echo $((NOW - 3600)) >> "$GW_RUN_DIR/net2/restarts.log"; done
check "live ignores restarts older than 5 minutes" "$BIN/gw-health" --live

echo 999999 > "$GW_RUN_DIR/net2/supervisor.pid"
check "live fails when the supervisor is gone" bash -c "! '$BIN/gw-health' --live"


# A standby has no segment addresses and no dnsmasq, and must still be ready:
# the operator treats a Ready standby as one that can take over.
health_env
echo standby > "$GW_RUN_DIR/role"
printf '#!/bin/bash\ncase "$*" in\n *"link show net2"*) echo "3: net2: <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 1400";;\nesac\n' > "$GW_IP"
printf '#!/bin/bash\nexit 0\n' > "$GW_SS"
check "ready passes on a standby with no address and no dnsmasq" "$BIN/gw-health" --ready
rm "$GW_RUN_DIR/net2/dnsmasq.conf"
echo 0 > "$GW_PROC_FWD"
check "ready still fails on a standby when ip_forward is 0" bash -c "! '$BIN/gw-health' --ready"
echo 1 > "$GW_PROC_FWD"
printf '#!/bin/bash\nexit 0\n' > "$GW_IP"
check "ready still fails on a standby when the segment link is down" bash -c "! '$BIN/gw-health' --ready"
echo active > "$GW_RUN_DIR/role"
check "ready on an active member still wants the address" bash -c "! '$BIN/gw-health' --ready"

# --- status -----------------------------------------------------------------

echo $$ > "$GW_RUN_DIR/net2/dnsmasq.child"
printf 'dnsmasq rejected net2.conf\n' > "$GW_RUN_DIR/net2/conf-rejected"
printf 'l1\nl2\nl3\n' > "$T/dnsmasq-net2.leases"
OUT=$(GW_LEASE_DIR=$T "$BIN/gw-status" 2>&1)
check "status is valid JSON" python3 -c 'import json,sys;json.loads(sys.argv[1])' "$OUT"
check "status reports a running segment" python3 -c 'import json,sys;d=json.loads(sys.argv[1]);assert d["segments"]["net2"]["running"] is True' "$OUT"
check "status counts leases" python3 -c 'import json,sys;d=json.loads(sys.argv[1]);assert d["segments"]["net2"]["leases"]==3' "$OUT"
check "status carries the rejection" python3 -c 'import json,sys;d=json.loads(sys.argv[1]);assert "rejected net2.conf" in d["segments"]["net2"]["rejected"]' "$OUT"
check "status carries the raw lease lines, so the BFF need not exec into the pod" python3 -c 'import json,sys;d=json.loads(sys.argv[1]);assert d["segments"]["net2"]["lines"]==["l1","l2","l3"]' "$OUT"
seq 1 600 | sed 's/^/1700000000 aa:bb:cc:dd:ee:01 10.0.0.1 host/' > "$T/dnsmasq-net2.leases"
OUT=$(GW_LEASE_DIR=$T "$BIN/gw-status" 2>&1)
check "status keeps at most 500 raw lease lines per segment" python3 -c 'import json,sys;d=json.loads(sys.argv[1]);assert len(d["segments"]["net2"]["lines"])==500' "$OUT"
printf 'l1\nl2\nl3\n' > "$T/dnsmasq-net2.leases"
rm -r "$T"

echo "== result: $PASS passed, $FAIL failed"
[ "$FAIL" = 0 ]
