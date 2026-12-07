#!/bin/bash
# Tests for router/bin/gw-agent, run with stubs for ip, arping, gw-health and
# gw-dhcpd so they need no root and no network.
#
#   router/test/test-agent.sh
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
  export GW_RUN_DIR=$T/run GW_IP=$T/ip GW_ARPING=$T/arping GW_HEALTH=$T/health GW_DHCPD=$T/dhcpd
  export GW_SEGMENT_ADDRS="net2=10.1.0.1/24 net3=10.2.0.1/24"
  export GW_STATESYNC=on GW_POD_IP=10.30.0.4 GW_LEASE_DIR=$T/leases GW_CONNTRACKD=$T/conntrackd
  mkdir -p "$GW_LEASE_DIR"
  # Stub conntrackd: the daemon form records its start and waits; the control forms are just logged.
  cat > "$GW_CONNTRACKD" <<STUB
#!/bin/bash
echo "conntrackd \$*" >> $T/calls
case "\$*" in *" -d "*|"-d "*) trap 'exit 0' TERM; while :; do sleep 0.2; done ;; esac
exit 0
STUB
  chmod +x "$GW_CONNTRACKD"
  mkdir -p "$GW_RUN_DIR"
  cat > "$GW_IP" <<STUB
#!/bin/bash
echo "ip \$*" >> $T/calls
case "\$*" in
  *"addr show dev net2"*) [ -f $T/has_addr ] && echo "3: net2 inet 10.1.0.1/24 scope global" ;;
  *"addr show dev net3"*) [ -f $T/has_addr ] && echo "4: net3 inet 10.2.0.1/24 scope global" ;;
  *"-o -4 addr show"*) echo "2: eth0    inet 10.30.0.4/23 brd 10.30.1.255 scope global eth0\\       valid_lft forever" ;;
esac
exit 0
STUB
  printf '#!/bin/bash\necho "arping $*" >> %s/calls\n' "$T" > "$GW_ARPING"
  printf '#!/bin/bash\nexit 0\n' > "$GW_HEALTH"
  # Stub supervisor: like gw-dhcpd it records its pid under /run/gw/<iface>/ and waits.
  cat > "$GW_DHCPD" <<STUB
#!/bin/bash
mkdir -p "$GW_RUN_DIR/\$1"
echo \$\$ > "$GW_RUN_DIR/\$1/supervisor.pid"
echo "dhcpd \$1" >> $T/calls
trap 'exit 0' TERM
while :; do sleep 0.2; done
STUB
  # Stub gw-lbd: like the real one it records its pid under /run/gw/lb/ and waits.
  export GW_LBD=$T/lbd
  cat > "$GW_LBD" <<STUB
#!/bin/bash
mkdir -p "$GW_RUN_DIR/lb"
echo \$\$ > "$GW_RUN_DIR/lb/gw-lbd.pid"
echo "lbd start" >> $T/calls
trap 'echo "lbd stopped" >> $T/calls; exit 0' TERM
while :; do sleep 0.2; done
STUB
  # Stub gw-ipsecd: pid under /run/gw/ipsec/. The config Secret is mounted, so swanctl.conf exists.
  export GW_IPSECD=$T/ipsecd GW_IPSEC_DIR=$T/ipsec-cfg
  mkdir -p "$GW_IPSEC_DIR"
  echo "connections {}" > "$GW_IPSEC_DIR/swanctl.conf"
  cat > "$GW_IPSECD" <<STUB
#!/bin/bash
mkdir -p "$GW_RUN_DIR/ipsec"
echo \$\$ > "$GW_RUN_DIR/ipsec/gw-ipsecd.pid"
echo "ipsecd start" >> $T/calls
trap 'echo "ipsecd stopped" >> $T/calls; exit 0' TERM
while :; do sleep 0.2; done
STUB
  chmod +x "$GW_IP" "$GW_ARPING" "$GW_HEALTH" "$GW_DHCPD" "$GW_LBD" "$GW_IPSECD"
}

# req <METHOD> <PATH> [body]: feed one HTTP request to the handler, print the reply.
req() {
  local body=${3:-}
  printf '%s %s HTTP/1.1\r\nHost: x\r\nContent-Length: %d\r\n\r\n%s' "$1" "$2" "${#body}" "$body" | "$BIN/gw-agent"
}
status() { head -1 | awk '{print $2}'; }
wait_for() { local n=$(($1 * 10)); shift; while [ "$n" -gt 0 ]; do "$@" >/dev/null 2>&1 && return 0; sleep 0.1; n=$((n - 1)); done; return 1; }
called() { grep -q -- "$1" "$T/calls" 2>/dev/null; }
stop_all() { pkill -f "$T/lbd" 2>/dev/null; pkill -f "$T/ipsecd" 2>/dev/null; pkill -f "$T/dhcpd" 2>/dev/null; pkill -f "$T/conntrackd" 2>/dev/null; sleep 0.3; rm -r "$T"; }

new_env
check "healthz answers 200 when gw-health passes" [ "$(req GET /healthz | status)" = 200 ]
printf '#!/bin/bash\necho "ip_forward is not 1" >&2; exit 1\n' > "$GW_HEALTH"
check "healthz answers 503 when gw-health fails" [ "$(req GET /healthz | status)" = 503 ]
check "unknown path answers 404" [ "$(req GET /nope | status)" = 404 ]
check "a role other than active or standby answers 400" [ "$(req POST /role 'role=boss&epoch=1' | status)" = 400 ]
check "an epoch of more than 12 digits answers 400" [ "$(req POST /role 'role=active&epoch=99999999999999999999' | status)" = 400 ]
check "a missing epoch answers 400" [ "$(req POST /role 'role=active' | status)" = 400 ]
stop_all

new_env
check "role active at epoch 5 answers 200" [ "$(req POST /role 'role=active&epoch=5' | status)" = 200 ]
check "active adds each segment address" sh -c "grep -q 'ip addr replace 10.1.0.1/24 dev net2' $T/calls && grep -q 'ip addr replace 10.2.0.1/24 dev net3' $T/calls"
check "active sends gratuitous ARP for each address" wait_for 3 sh -c "grep -q 'arping -U .*-I net2 10.1.0.1' $T/calls && grep -q 'arping -U .*-I net3 10.2.0.1' $T/calls"
check "active starts a supervisor per segment" wait_for 3 sh -c "grep -q 'dhcpd net2' $T/calls && grep -q 'dhcpd net3' $T/calls"
check "active starts the load balancer daemon" wait_for 3 called "lbd start"
check "active starts the IPsec daemon" wait_for 3 called "ipsecd start"
check "role file says active" [ "$(cat "$GW_RUN_DIR/role")" = active ]
check "epoch file says 5" [ "$(cat "$GW_RUN_DIR/epoch")" = 5 ]
check "GET /role reports the role and epoch last accepted" [ "$(req GET /role | tail -1)" = "role=active&epoch=5" ]
touch "$T/has_addr"
before=$(grep -c 'arping' "$T/calls")
req POST /role 'role=active&epoch=5' >/dev/null
sleep 0.5
check "the same order again sends no gratuitous ARP for an address already there" [ "$(grep -c 'arping' "$T/calls")" = "$before" ]
check "the same order again starts no second load balancer daemon" [ "$(grep -c 'lbd start' "$T/calls")" = 1 ]
rm "$T/has_addr"
check "the same order again starts no second IPsec daemon" [ "$(grep -c 'ipsecd start' "$T/calls")" = 1 ]
check "a lower epoch is refused with 409" [ "$(req POST /role 'role=standby&epoch=4' | status)" = 409 ]
check "the refused request changed nothing" [ "$(cat "$GW_RUN_DIR/role")" = active ]
check "the same role at the same epoch answers 200" [ "$(req POST /role 'role=active&epoch=5' | status)" = 200 ]
check "role standby at epoch 6 answers 200" [ "$(req POST /role 'role=standby&epoch=6' | status)" = 200 ]
check "standby removes each segment address" sh -c "grep -q 'ip addr del 10.1.0.1/24 dev net2' $T/calls && grep -q 'ip addr del 10.2.0.1/24 dev net3' $T/calls"
check "standby stops the supervisors" wait_for 3 sh -c "! kill -0 \$(cat $T/gone 2>/dev/null || echo 0) 2>/dev/null; ! pgrep -f '$T/dhcpd' >/dev/null"
check "standby stops the load balancer daemon" wait_for 3 called "lbd stopped"
check "standby stops the IPsec daemon" wait_for 3 called "ipsecd stopped"
check "standby clears the segment run directories" sh -c "[ ! -e $GW_RUN_DIR/net2 ] && [ ! -e $GW_RUN_DIR/net3 ]"
check "role file says standby" [ "$(cat "$GW_RUN_DIR/role")" = standby ]
stop_all

new_env
rm -r "$GW_IPSEC_DIR"
req POST /role 'role=active&epoch=1' >/dev/null
sleep 0.5
check "active starts no IPsec daemon when the Secret is not mounted" sh -c "! grep -q 'ipsecd start' $T/calls"
stop_all

new_env
rm "$GW_IPSEC_DIR/swanctl.conf"
req POST /role 'role=active&epoch=1' >/dev/null
check "active starts the IPsec daemon when the directory is there but has no config yet (it idles)" wait_for 3 called "ipsecd start"
stop_all

echo "== state sync and lease relay"
new_env
check "peer with a bad address answers 400" [ "$(req POST /peer 'ip=10.0.0.1;reboot' | status)" = 400 ]
check "peer answers 200" [ "$(req POST /peer 'ip=10.30.0.5' | status)" = 200 ]
check "peer writes a unicast config with both addresses" sh -c "grep -q 'IPv4_address 10.30.0.4' $GW_RUN_DIR/conntrackd.conf && grep -q 'IPv4_Destination_Address 10.30.0.5' $GW_RUN_DIR/conntrackd.conf"
check "the sync channel names the interface that holds the pod address" grep -q 'Interface eth0' $GW_RUN_DIR/conntrackd.conf
check "peer starts conntrackd" wait_for 3 sh -c "grep -q 'conntrackd -d -C $GW_RUN_DIR/conntrackd.conf' $T/calls"
n=$(grep -c 'conntrackd -d' "$T/calls")
req POST /peer 'ip=10.30.0.5' >/dev/null; sleep 0.3
check "the same peer again does not restart it" [ "$(grep -c 'conntrackd -d' "$T/calls")" = "$n" ]
req POST /peer 'ip=10.30.0.9' >/dev/null
check "a new peer restarts it with the new address" wait_for 3 sh -c "grep -q 'IPv4_Destination_Address 10.30.0.9' $GW_RUN_DIR/conntrackd.conf && [ \$(grep -c 'conntrackd -d' $T/calls) = $((n + 1)) ]"
req POST /role 'role=active&epoch=1' >/dev/null
check "becoming active commits the synced connections" wait_for 3 sh -c "grep -qE 'conntrackd .*-c' $T/calls"
req POST /role 'role=standby&epoch=2' >/dev/null
check "becoming standby asks for a resync" wait_for 3 sh -c "grep -qE 'conntrackd .*-n' $T/calls"
stop_all

echo "== conntrackd that forks like the real one"
new_env
# Stub daemon: "conntrackd -d" forks a child and the parent exits at once, so $! is a dead pid.
# The child refuses to start while the lock file exists, records the peer it was given, and
# removes the lock when it is told to stop.
cat > "$T/ctd-daemon" <<STUB
#!/bin/bash
conf=\$3
lock=\$(awk '/LockFile/ {print \$2}' "\$conf")
[ -e "\$lock" ] && { echo "lock held" >> $T/daemon.log; exit 1; }
: > "\$lock"
echo "start \$(awk '/IPv4_Destination_Address/ {for (i = 1; i <= NF; i++) if (\$i == "IPv4_Destination_Address") print \$(i + 1)}' "\$conf")" >> $T/daemon.log
trap 'rm -f "\$lock"; exit 0' TERM
while :; do sleep 0.2; done
STUB
chmod +x "$T/ctd-daemon"
cat > "$GW_CONNTRACKD" <<STUB
#!/bin/bash
echo "conntrackd \$*" >> $T/calls
case "\$*" in "-d "*) "$T/ctd-daemon" "\$@" </dev/null >/dev/null 2>&1 & ;; esac
exit 0
STUB
daemons() { ps -axo args= | grep -c "[c]td-daemon -d -C"; }
req POST /peer 'ip=10.30.0.5' >/dev/null
check "a forking daemon starts for the first peer" wait_for 3 sh -c "grep -q 'start 10.30.0.5' $T/daemon.log"
req POST /peer 'ip=10.30.0.5' >/dev/null; sleep 0.5
check "the same peer again leaves the one daemon alone" sh -c "[ \$(grep -c '^start' $T/daemon.log) = 1 ] && [ \$(ps -axo args= | grep -c '[c]td-daemon -d -C') = 1 ]"
req POST /peer 'ip=10.30.0.9' >/dev/null
check "a new peer replaces the daemon with one on the new address" wait_for 5 sh -c "grep -q 'start 10.30.0.9' $T/daemon.log"
check "exactly one daemon is left after a peer change" sh -c "[ \$(ps -axo args= | grep -c '[c]td-daemon -d -C') = 1 ]"
check "no start was refused by a held lock" sh -c "! grep -q 'lock held' $T/daemon.log"
pkill -f "$T/ctd-daemon" 2>/dev/null
stop_all

new_env
export GW_STATESYNC=off
got=$(req POST /peer 'ip=10.30.0.5' | status)
check "peer with state sync off answers 200" [ "$got" = 200 ]
check "peer with state sync off starts nothing" sh -c "! grep -q 'conntrackd -d' $T/calls 2>/dev/null"
stop_all

new_env
printf 'leasedata net2\n' > "$GW_LEASE_DIR/dnsmasq-net2.leases"
check "GET /leases/net2 returns the lease file" [ "$(req GET /leases/net2 | tail -1)" = "leasedata net2" ]
check "GET /leases/net3 with no file answers 404" [ "$(req GET /leases/net3 | status)" = 404 ]
check "an interface name that is not netN answers 400" [ "$(req GET /leases/..%2Fetc | status)" = 400 ]
echo standby > "$GW_RUN_DIR/role"
got=$(req POST /leases/net2 'new lease line' | status)
check "a standby takes a lease file" [ "$got" = 200 ]
check "the lease file holds what was sent" [ "$(cat "$GW_LEASE_DIR/dnsmasq-net2.leases")" = "new lease line" ]
echo active > "$GW_RUN_DIR/role"
got=$(req POST /leases/net2 'x' | status)
check "an active member refuses a lease file" [ "$got" = 409 ]
stop_all

# GET /peer-health?ip=<peer>: does this member get a status reply from the peer's status port right now.
new_env
export GW_PEERPROBE=$T/peerprobe
cat > "$GW_PEERPROBE" <<STUB
#!/bin/bash
echo "probe \$*" >> $T/calls
[ -f $T/peer_up ] && exit 0
exit 1
STUB
chmod +x "$GW_PEERPROBE"
touch "$T/peer_up"
out=$(req GET '/peer-health?ip=10.30.0.5')
check "peer-health answers 200 when the peer's status port answers" [ "$(printf '%s' "$out" | status)" = 200 ]
check "peer-health says reachable=true" [ "$(printf '%s' "$out" | tail -1)" = "reachable=true" ]
check "peer-health probes the peer's status port, never the control port" grep -q 'probe 10.30.0.5 9102' "$T/calls"
rm -f "$T/peer_up"
out=$(req GET '/peer-health?ip=10.30.0.5')
check "peer-health answers 200 when it cannot connect" [ "$(printf '%s' "$out" | status)" = 200 ]
check "peer-health says reachable=false" [ "$(printf '%s' "$out" | tail -1)" = "reachable=false" ]
: > "$T/calls"
check "peer-health without an ip answers 400" [ "$(req GET /peer-health | status)" = 400 ]
check "peer-health with a name instead of an address answers 400" [ "$(req GET '/peer-health?ip=evil.example.com' | status)" = 400 ]
check "peer-health with a shell-looking value answers 400" [ "$(req GET '/peer-health?ip=1.2.3.4;id' | status)" = 400 ]
check "a refused peer-health request probes nothing" sh -c "! grep -q probe $T/calls"
unset GW_PEERPROBE
# The real probe: it needs an actual status reply, not just a connection.
serve() { # <mode> <port file>; mode "status" sends a JSON start, "hang" accepts and says nothing
  python3 -I - "$1" "$2" <<'PY' &
import socket, sys, time
s = socket.socket(); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
s.bind(("127.0.0.1", 0)); s.listen(4)
open(sys.argv[2], "w").write(str(s.getsockname()[1]))
while True:
    c, _ = s.accept()
    if sys.argv[1] == "status":
        c.sendall(b'{"segments":{}}'); c.close()
    else:
        time.sleep(30)
PY
  for _ in 1 2 3 4 5 6 7 8 9 10 20 30; do [ -s "$2" ] && break; sleep 0.1; done
}
if ! command -v timeout >/dev/null 2>&1; then # no GNU timeout on this machine: a stand-in for the router's
  mkdir -p "$T/bin"
  printf '#!/usr/bin/env python3\nimport subprocess, sys\ntry:\n    sys.exit(subprocess.run(sys.argv[2:], timeout=float(sys.argv[1])).returncode)\nexcept subprocess.TimeoutExpired:\n    sys.exit(124)\n' > "$T/bin/timeout"
  chmod +x "$T/bin/timeout"; PATH=$T/bin:$PATH
fi
serve status "$T/port_ok"; ok_pid=$!
serve hang "$T/port_hang"; hang_pid=$!
export GW_STATUS_PORT=$(cat "$T/port_ok")
out=$(req GET '/peer-health?ip=127.0.0.1')
check "a status reply means reachable=true" [ "$(printf '%s' "$out" | tail -1)" = "reachable=true" ]
export GW_STATUS_PORT=$(cat "$T/port_hang")
out=$(req GET '/peer-health?ip=127.0.0.1')
check "a port that accepts but sends nothing is reachable=false" [ "$(printf '%s' "$out" | tail -1)" = "reachable=false" ]
export GW_STATUS_PORT=1
out=$(req GET '/peer-health?ip=127.0.0.1')
check "a closed port is reachable=false" [ "$(printf '%s' "$out" | tail -1)" = "reachable=false" ]
unset GW_STATUS_PORT
kill "$ok_pid" "$hang_pid" 2>/dev/null
stop_all

# A client that connects and then says nothing (or stops half way) must not hold
# one of the four connections for ever.
new_env
stall() { # <seconds the client stays silent> <what it sends first>; prints how long the handler ran
  { printf '%b' "$2"; sleep "$1"; } | { local t0=$SECONDS; GW_READ_TIMEOUT=1 "$BIN/gw-agent" >/dev/null 2>&1; echo $((SECONDS - t0)); } 2>/dev/null
}
check "a connection that sends nothing is closed within the read timeout" [ "$(stall 5 '')" -le 3 ]
check "a request line with no header end is closed within the read timeout" [ "$(stall 5 'GET /healthz HTTP/1.1\r\nHost: x\r\n')" -le 3 ]
check "a body shorter than its Content-Length is closed within the read timeout" [ "$(stall 5 'POST /role HTTP/1.1\r\nContent-Length: 40\r\n\r\nrole=a')" -le 3 ]
stop_all

echo "== result: $PASS passed, $FAIL failed"
[ "$FAIL" = 0 ]
