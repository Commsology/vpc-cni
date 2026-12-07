#!/bin/bash
# Scenario T22: flow monitoring shows the real traffic of the T19 VMs, costs no
# more than 5 % throughput, and leaves nothing behind. One cluster (prod)
# (spec 2026-10-29-flow-monitoring-design.md, "Live test (T22)").
#
#   PROD_ENV=<file> test/e2e/rovs/flows.sh [up|check|down|all]
#
# The env file is the one traceflow.sh uses: CTX, VPC_ID, PGW_ID, RG_ID, ZONE
# and, if needed, KUBECONFIG and IBMCLOUD_HOME. Optional:
#   CLOUD_LOGS_ENDPOINT, CLOUD_LOGS_KEY_SECRET   step 8 (skipped when unset)
#   RELEASE (rovs-vpc-cni-lite), CHART (the chart in this repo), APP_NS
#
# up:    traceflow.sh up (the T19 VMs; tf-b also serves a 100 MB file), the test
#        security group opened for iperf3 (5201 tcp and udp), a note of each
#        worker's /sys/fs/bpf, then a helm upgrade of the release with
#        --reuse-values --set flowMonitoring.enabled=true (the values file pins
#        stay), then iperf3 and fio installed in tf-a and tf-b.
# Before up: the release must have flowMonitoring.enabled false, a non-empty
# flowMonitoring.internalRanges and a digest-pinned agent image (helm get values
# -a). Otherwise up says why and changes nothing.
# check: the spec's steps in this order. Pass rule in brackets. If check is
#        killed, run down: it removes the iptables block and the agent changes.
#   (1)  VM to VM on one worker, across workers, the internet to tf-b through
#        its floating IP, tf-c through the gateway, and tf-c out through the
#        gateway: each shows under the right VM within 90 s [row with that peer].
#   (1a) after (1): unknownAgentRecords and outOfRangeRecords in the status are
#        0 [rulings 11 and 13: the management-port address assumption].
#   (1b) records per minute per worker, and the store's bytes a day: recorded,
#        not judged.
#   (1c) under that normal load, every worker's recorder kept up: each worker
#        has agentDroppedFlows 0 in the status and no agentMetricsErrors entry
#        [a worker with no count read fails too].
#   (2)  one UDP datagram tf-a -> tf-b:5353 shows [row with 1+ packets].
#   (3)  a 100 MB transfer at 1500 KB/s (about 70 s): tf-b's bytes within 2 % of
#        100 MB plus 66 bytes of headers for each packet in the rows, in two or
#        more different minutes. A running total would overshoot at once.
#   (4)  tf-d, which no policy selects, shows [row; no policy object in tf-e2e].
#   (6)  the collector restarts: every completed minute read before is still
#        there after [no row lost], and the restart shows as a "collector not
#        running" gap [a gap with that reason since the restart began].
#   (cycle) the feature is switched off then on: the store volume is kept, the
#        agents and their attachments are gone while it is off (step 9), and
#        the history is back after [claim kept, no row lost, same historyFrom].
#   (7)  the agent on one worker is removed: the console names that worker as
#        missing data within 4 minutes [a gap with that node].
#   (7b) one worker's path to the collector is blocked: the console names that
#        worker within 4 minutes [a gap with that node].
#   (8)  Cloud Logs on: a send arrives [lastSend set, no dropped batch]. Skipped
#        with a message when CLOUD_LOGS_ENDPOINT or CLOUD_LOGS_KEY_SECRET is unset.
#   (7d) the time to answer a 7-day window (7 days less 5 minutes) for each test
#        VM and for top talkers: recorded, not judged. Over 20 s means the plan
#        gets an hourly roll-up task (ruling 25).
#   (5)  the agent's cost: iperf3 TCP, iperf3 -u -l 128, iperf3 -P 32 and fio on
#        the VM disk, four runs with the agent on and four off, alternating
#        [fail when any median drop is over 5 %; the agent's CPU is recorded].
#        fio writes to prod storage (Ceph): THE OWNER MUST AGREE A QUIET STORAGE
#        WINDOW with other sessions first, then run with
#        T22_STORAGE_WINDOW_AGREED=1. Without it fio is skipped with a SKIP line.
#        The UDP run is capped at 2 Gbit/s; the 32-stream run lasts 30 s.
# down:  restore the agent, remove the block, set the chart back to off, then
#        traceflow.sh down, then check nothing is left (no agent DaemonSet, no
#        agent process or link on any worker, no new /sys/fs/bpf entry). The
#        store claim stays: it is kept by design until an admin deletes it.
# all:   up, check and down; down runs even when a step fails midway.
#
# BILLS: what traceflow.sh bills (two floating IPs and four VMs' interfaces),
# the store volume (kept after down), and a Cloud Logs test instance for step 8.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${PROD_ENV:?file with the prod site settings}"
. "$PROD_ENV"
: "${CTX:?}" "${VPC_ID:?}" "${PGW_ID:?}" "${RG_ID:?}" "${ZONE:?}"
APP=${APP_NS:-rovs-vpc-cni-lite}
RELEASE=${RELEASE:-rovs-vpc-cni-lite}
CHART=${CHART:-$HERE/../../../deploy/helm/rovs-vpc-cni-lite}
PORT=${PORT:-18450}
NS=tf-e2e
GW=tf-gw
NAME=tf-e2e SA=tf-e2e-viewer
A=${A:-10.250.3.10} B=${B:-10.250.3.11} D=${D:-10.250.3.12} C=10.254.51.10
LIMIT=${LIMIT:-900}
# The same work folder as traceflow.sh: it holds the SSH key and the BFF token.
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/traceflow}
export WORK PROD_ENV
mkdir -p "$WORK" && chmod 700 "$WORK"
RESULTS=$WORK/flows-results.txt
# check prints the last error of a failed wait_for row check from this file.
export WAIT_FOR_ERR=$WORK/wait-last-error
# Present only while this run has flow monitoring switched on; down undoes only that.
ON_RECORD=$WORK/flows-switched-on
BLOCK_TAG=flows-e2e

js() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)"; }
note() { echo "$*" | tee -a "$RESULTS"; }
workers() { k get nodes -l node-role.kubernetes.io/worker -o name | sed 's|node/||'; }
gw_fip() { k -n $NS get vng $GW -o jsonpath='{.status.floatingIP}' 2>/dev/null; }
b_fip() { k -n $NS get vvm tf-b -o jsonpath='{.status.networks[0].fipAddress}' 2>/dev/null; }
sg_id() { ibmcloud is security-groups --all-resource-groups --output json 2>/dev/null | js "' '.join(x['id'] for x in d if x['name']=='$NAME' and x.get('vpc', {}).get('id') == '$VPC_ID')"; }
agent_ds() { k -n "$APP" get ds -l app.kubernetes.io/component=flow-agent -o name 2>/dev/null; }
collector_deploy() { k -n "$APP" get deploy -l app.kubernetes.io/component=flow-collector -o name 2>/dev/null; }
collector_pvc() { k -n "$APP" get pvc -l app.kubernetes.io/component=flow-collector -o name 2>/dev/null; }
agent_pods() { k -n "$APP" get pods -l app.kubernetes.io/component=flow-agent -o name 2>/dev/null; }

# launcher <vm>: the running virt-launcher pod of a VM.
launcher() { k -n $NS get pod -l "kubevirt.io=virt-launcher,kubevirt.io/domain=$1" --field-selector=status.phase=Running -o jsonpath='{.items[0].metadata.name}'; }
# ga <pod> <vm> <json>: one QEMU guest agent command. virtctl ssh cannot reach a
# VM that has only a LocalNet interface on prod (the launcher pod has no route
# to its address), so every guest command goes through the agent instead.
ga() { k -n $NS exec "$1" -c compute -- virsh qemu-agent-command "${NS}_$2" "$3"; }
# MAILBOX: the directory a guest's runner watches (traceflow.sh starts it from
# cloud-init when RUNNER is set). The agent is confined by SELinux and has no
# network, so on drops the command in a file and the runner, which is not
# confined, runs it as root.
MAILBOX=/var/tmp/e2e
# on <vm> <command>: run a command in a guest as root, print its output and
# return its exit code. Gives up after ON_LIMIT seconds (return 124).
#
# targets_pod <command>: the command names a pod-network address (10.128.x or
# 172.23.x). Every measured flow must use LocalNet or Layer2 addresses.
targets_pod() { printf '%s' "$1" | grep -Eq '(^|[^0-9])(10\.128\.|172\.23\.)'; }
no_pod_targets() { [ -f "$WORK/on.log" ] && ! grep -Eq '(^|[^0-9])(10\.128\.|172\.23\.)' "$WORK/on.log"; }
on() {
  printf '%s\n' "$2" >> "$WORK/on.log"
  ! targets_pod "$2" || { echo "refused: $2 targets a pod-network address" >&2; return 97; }
  local pod n end
  pod=$(launcher "$1" 2>/dev/null) && [ -n "$pod" ] || return 1
  n="$$-$RANDOM-$SECONDS"
  gx "$pod" "$1" "mkdir -p -m 1777 $MAILBOX && cat > $MAILBOX/t.$n && mv $MAILBOX/t.$n $MAILBOX/c.$n" "$2" >/dev/null || return 1
  end=$((SECONDS + ${ON_LIMIT:-600}))
  until gx "$pod" "$1" "test -f $MAILBOX/r.$n" >/dev/null 2>&1; do
    [ $SECONDS -ge $end ] && return 124
    sleep 1
  done
  gx "$pod" "$1" "r=\$(cat $MAILBOX/r.$n); cat $MAILBOX/o.$n; cat $MAILBOX/e.$n >&2; rm -f $MAILBOX/[ceort].$n; exit \$r"
}
# gx <pod> <vm> <script> [stdin]: one command in the guest agent's own (confined)
# context: print its output and return its exit code. It cannot open network
# connections, so measured traffic goes through the runner (see on).
gx() {
  local req pid st end
  req=$(python3 -c '
import base64,json,sys
a={"path":"/bin/sh","arg":["-c",sys.argv[1]],"capture-output":True}
if len(sys.argv) > 2: a["input-data"]=base64.b64encode(sys.argv[2].encode()).decode()
print(json.dumps({"execute":"guest-exec","arguments":a}))' "$3" ${4+"$4"})
  pid=$(ga "$1" "$2" "$req" 2>/dev/null | js "d['return']['pid']") && [ -n "$pid" ] || return 1
  end=$((SECONDS + 60))
  while [ $SECONDS -lt $end ]; do
    # A VM under heavy load may not answer one poll; ask again until the limit.
    st=$(ga "$1" "$2" "{\"execute\":\"guest-exec-status\",\"arguments\":{\"pid\":$pid}}" 2>/dev/null) || { sleep 2; continue; }
    if [ "$(printf '%s' "$st" | js "int(d['return']['exited'])" 2>/dev/null)" = 1 ]; then
      printf '%s' "$st" | python3 -c '
import base64,json,sys
r=json.load(sys.stdin)["return"]
sys.stdout.write(base64.b64decode(r.get("out-data","")).decode(errors="replace"))
sys.stderr.write(base64.b64decode(r.get("err-data","")).decode(errors="replace"))
sys.exit(r.get("exitcode",1))'
      return $?
    fi
    sleep 1
  done
  return 124
}
# ready <vm>: the guest's runner answers.
ready() { ON_LIMIT=20 on "$1" true; }
# node_sh <node> <command>: run a command on a worker's own file system.
node_sh() { k debug "node/$1" --to-namespace="$APP" -q -- chroot /host sh -c "$2" 2>/dev/null; }
# node_sh_v: the same, but its errors are shown (the iptables block must never fail unseen).
node_sh_v() { k debug "node/$1" --to-namespace="$APP" -q -- chroot /host sh -c "$2"; }

# flows_switch <true|false> [extra --set arguments]: change only the chart switch;
# every other value, the pins in the values file included, stays as released.
# T22_EXTRA_SET (for example "--set flowMonitoring.auth.enabled=true") adds
# --set arguments to every switch; it is split on spaces.
flows_switch() {
  local on=$1 try; shift
  # shellcheck disable=SC2206
  local extra=(${T22_EXTRA_SET:-})
  # A dropped API connection fails an upgrade that a second try completes.
  for try in 1 2 3; do
    helm --kube-context "$CTX" -n "$APP" upgrade "$RELEASE" "$CHART" --reuse-values \
      --set "flowMonitoring.enabled=$on" ${extra[@]+"${extra[@]}"} "$@" --wait --timeout 10m >/dev/null && return 0
    [ "$try" = 3 ] || sleep "${FLOW_RETRY_PAUSE:-20}"
  done
  return 1
}

# ---- the BFF -----------------------------------------------------------------
forward() {
  stop_forward
  oc --context "$CTX" -n "$APP" port-forward svc/rovs-vpc-cni-lite-bff "$PORT:8443" >/dev/null 2>&1 &
  PF=$!
  ( umask 077; printf 'Authorization: Bearer %s\n' "$(k -n "$APP" create token $SA --duration=3h)" > "$WORK/hdr" )
  sleep 5
}
stop_forward() { [ -z "${PF:-}" ] || kill "$PF" 2>/dev/null; PF=; }
# q <path>: a BFF read. An empty or non-JSON reply (a dropped port-forward) is tried again, 3 tries
# Q_RETRY_PAUSE (2) s apart; if it still fails it says "BFF unreachable" on stderr and returns 1.
q() {
  local try out
  for try in 1 2 3; do
    out=$(curl -sk --max-time 30 -H "@$WORK/hdr" "https://localhost:$PORT/api/v1/flows/$1")
    if printf '%s' "$out" | python3 -c 'import json,sys;json.load(sys.stdin)' >/dev/null 2>&1; then printf '%s\n' "$out"; return 0; fi
    [ "$try" = 3 ] || sleep "${Q_RETRY_PAUSE:-2}"
  done
  echo "BFF unreachable: no JSON reply for flows/$1 after 3 tries (port-forward or BFF pod down?)" >&2
  return 1
}
http_code() { curl -sk -o /dev/null -w '%{http_code}' --max-time 30 -H "@$WORK/hdr" "https://localhost:$PORT/api/v1/flows/$1"; }
status_field() { local out; out=$(q status) || return 1; printf '%s' "$out" | js "d$1"; }
# slow_q <path>: like q, for a 7-day window; prints "<http code> <seconds>".
slow_q() { curl -sk -o /dev/null -w '%{http_code} %{time_total}' --max-time 90 -H "@$WORK/hdr" "https://localhost:$PORT/api/v1/flows/$1"; }
vmrows() { q "vm?namespace=$NS&name=$1&window=live"; }
iso_ago() { python3 -c "import datetime as t;print((t.datetime.now(t.timezone.utc)-t.timedelta(minutes=$1)).strftime('%Y-%m-%dT%H:%M:00Z'))"; }

# has_row <vm> <peer or -> <port or -> [min packets]: the VM's rows (last 5 minutes) hold that peer and port.
has_row() {
  local out; out=$(vmrows "$1") || return 2
  printf '%s' "$out" | python3 -c "
import json,sys
d=json.load(sys.stdin)
ok=any(('$2'=='-' or r['peer']=='$2') and ('$3'=='-' or r['servicePort']==int('$3')) and r['packetsOut']+r['packetsIn']>=int('${4:-1}') for r in d['rows'])
if not ok: print('no row for $1 with peer $2 port $3 (BFF answered; %d rows)' % len(d['rows']), file=sys.stderr)
sys.exit(0 if ok else 1)"
}
# gap_names <node>: the last 5 minutes' gaps name that node.
gap_names() { q "top?window=live&limit=1" | js "int(any(g['node']=='$1' for g in d['gaps']))" | grep -q 1; }
# guest <vm> <command>: a command in a guest that must succeed.
guest() { on "$1" "$2" >/dev/null; }

# ---- leftovers ---------------------------------------------------------------
# bpf_count <node>: pins under /sys/fs/bpf other than crun's per-container ones, which change whenever any pod starts.
bpf_count() { node_sh "$1" 'find /sys/fs/bpf -not -path "/sys/fs/bpf/crun/*" | wc -l' | tr -d ' \r'; }
# agent_left <node>: the number of agent processes plus links they hold. The
# kernel cuts a process name (comm) at 15 characters, so the agent shows as
# "netobserv-ebpf-"; the prefix match '^netobserv' holds for that.
agent_left() {
  local out; out=$(node_sh "$1" "echo \$(ps -eo comm= | grep -c '^netobserv') \$(bpftool link show 2>/dev/null | grep -c netobserv)")
  [ "$(echo "$out" | tr -d '\r' | tr ' ' '\n' | grep -c '^0$')" = 2 ] && echo 0 || echo "${out:-unreadable}"
}
no_new_pins() {
  local n=$1 before now
  before=$(cat "$WORK/bpf-before.$n" 2>/dev/null) || return 2
  now=$(bpf_count "$n")
  [ -n "$now" ] && [ "$now" -le "$before" ]
}
ds_gone() { [ -z "$(agent_ds)" ]; }
# agent_gone <node>: the agent process has exited and its links are gone (it can take a few seconds after the DaemonSet).
agent_gone() { [ "$(agent_left "$1")" = 0 ]; }
# leftovers <label>: step 9. No agent DaemonSet, and on every worker no agent
# process or link, and no new /sys/fs/bpf entry.
leftovers() {
  local label=$1 n
  check "$label: no agent DaemonSet" wait_for 180 ds_gone
  for n in $(workers); do
    check "$label: $n holds no agent process or link" wait_for 120 agent_gone "$n"
    if [ -f "$WORK/bpf-before.$n" ]; then
      check "$label: $n has no new /sys/fs/bpf entry" wait_for 120 no_new_pins "$n"
    else
      echo "SKIP  $label: $n has no /sys/fs/bpf note from up"
    fi
  done
}

# ---- up ----------------------------------------------------------------------
guard() {
  local owner
  if owner=$(k get ns $NS -o jsonpath='{.metadata.labels.e2e-owner}' 2>/dev/null); then
    [ "$owner" = traceflow ] || { echo "$CTX has a namespace $NS this script did not make"; exit 2; }
  fi
}

# release_ok: refuse to start on a release that is not ready for this test. It
# reads only. Prints why and returns 1.
release_ok() {
  local v
  v=$(helm --kube-context "$CTX" -n "$APP" get values "$RELEASE" -a -o json 2>/dev/null) || { echo "refusing: helm get values $RELEASE failed; nothing changed"; return 1; }
  printf '%s' "$v" | python3 -c "
import json,re,sys
try:
    d=json.load(sys.stdin)
    f=(d.get('flowMonitoring') or {}) if isinstance(d,dict) else None
except ValueError: f=None
bad=[]
if f is None: bad.append('the release values are not readable')
else:
    if f.get('enabled') is not False: bad.append('flowMonitoring.enabled is not false (a run needs it off at the start)')
    if not f.get('internalRanges'): bad.append('flowMonitoring.internalRanges is empty (the agent would keep and send cluster-internal flows)')
    if not re.search(r'@sha256:[0-9a-f]{64}\$', (f.get('agent') or {}).get('image') or ''): bad.append('the agent image is not pinned by digest')
for b in bad: print('refusing: ' + b + '; nothing changed')
sys.exit(1 if bad else 0)"
}
up() {
  release_ok || exit 1
  : > "$WORK/on.log"
  RUNNER=1 SERVE_BIGFILE=1 "$HERE/traceflow.sh" up || { echo "traceflow.sh up failed"; exit 1; }
  local sg n
  wait_for 600 ready tf-a || { echo "no runner in tf-a"; exit 1; }
  wait_for 600 ready tf-b || { echo "no runner in tf-b"; exit 1; }
  wait_for 600 ready tf-d || { echo "no runner in tf-d"; exit 1; }
  wait_for 600 ready tf-c || { echo "no runner in tf-c"; exit 1; }
  sg=$(sg_id)
  [ -n "$sg" ] || { echo "the test security group is missing"; exit 1; }
  # iperf3 listens on 5201 (tcp and udp); T19's group opens only 8080, 80 and icmp.
  ibmcloud is security-group-rule-add "$sg" inbound tcp --port-min 5201 --port-max 5201 >/dev/null &&
    ibmcloud is security-group-rule-add "$sg" inbound udp --port-min 5201 --port-max 5201 >/dev/null || { echo "iperf3 rules not added"; exit 1; }
  for n in $(workers); do bpf_count "$n" > "$WORK/bpf-before.$n"; done
  date -u +%FT%TZ > "$ON_RECORD"
  flows_switch true || { echo "helm upgrade to enabled failed"; exit 1; }
  wait_for 600 sh -c "[ -n \"\$(oc --context '$CTX' -n '$APP' get ds -l app.kubernetes.io/component=flow-agent -o name)\" ]" || { echo "no agent DaemonSet"; exit 1; }
  k -n "$APP" rollout status "$(agent_ds)" --timeout=300s >/dev/null || { echo "agents not ready"; exit 1; }
  k -n "$APP" rollout status "$(collector_deploy)" --timeout=300s >/dev/null || { echo "collector not ready"; exit 1; }
  wait_for 600 on tf-a "command -v iperf3 && command -v fio" || { echo "tools not installed in tf-a"; exit 1; }
  wait_for 600 on tf-b "command -v iperf3 && (systemctl stop firewalld 2>/dev/null; systemd-run --unit=iperf3-srv iperf3 -s >/dev/null 2>&1 || true)" || { echo "iperf3 not started in tf-b"; exit 1; }
  echo "up: gateway $(gw_fip), tf-b $(b_fip), agents $(agent_pods | wc -l | tr -d ' ')"
}

# ---- check, in the spec's order -----------------------------------------------
step1() {
  local me gw bf
  me=$(curl -4 -s --max-time 10 https://ifconfig.me) gw=$(gw_fip) bf=$(b_fip)
  echo "this machine $me, gateway $gw, tf-b $bf"
  guest tf-d "curl -s -o /dev/null --max-time 8 http://$B:8080/"
  guest tf-a "curl -s -o /dev/null --max-time 8 http://$B:8080/"
  curl -s -o /dev/null --max-time 8 "http://$bf:8080/"
  curl -s -o /dev/null --max-time 8 "http://$gw/"
  guest tf-c "curl -sk -o /dev/null --max-time 8 https://1.1.1.1/"
  check "(1) one worker: tf-d's row names tf-b" wait_for 90 has_row tf-d "$B" 8080
  check "(1) one worker: tf-b's row names tf-d" wait_for 90 has_row tf-b "$D" 8080
  check "(1) across workers: tf-a's row names tf-b" wait_for 90 has_row tf-a "$B" 8080
  check "(1) across workers: tf-b's row names tf-a" wait_for 90 has_row tf-b "$A" 8080
  check "(1) internet to tf-b through its floating IP: tf-b's row names this machine" wait_for 90 has_row tf-b "$me" 8080
  check "(1) internet to tf-c through the gateway: tf-c has an inbound row on 8080" wait_for 90 has_row tf-c - 8080
  check "(1) tf-c out through the gateway: tf-c's row names 1.1.1.1" wait_for 90 has_row tf-c 1.1.1.1 443
  check "(1a) no record refused for its agent address" test "$(status_field "['unknownAgentRecords']")" = 0
  check "(1a) no record refused for its time" test "$(status_field "['outOfRangeRecords']")" = 0
  note "info (1a): agentMismatchRecords=$(status_field "['agentMismatchRecords']") undecodedRecords=$(status_field "['undecodedRecords']") agentNotReadyRecords=$(status_field "['agentNotReadyRecords']") ambiguousAddressRecords=$(status_field "['ambiguousAddressRecords']")"
}

step1b() {
  local line
  line=$(for v in tf-a tf-b tf-c tf-d; do vmrows $v; done | python3 -c "
import json,sys,collections
dec=json.JSONDecoder(); s=sys.stdin.read(); i=0; per=collections.Counter()
while i<len(s):
    while i<len(s) and s[i].isspace(): i+=1
    if i>=len(s): break
    d,i=dec.raw_decode(s,i)
    for r in d['rows']: per[r['node']]+=1
print(' '.join('%s=%.1f' % (n,c/5) for n,c in sorted(per.items())) or 'none')")
  note "1b: rows a minute by worker for the four test VMs (last 5 minutes): $line; store bytesPerDay=$(status_field "['bytesPerDay']")"
  check "(1b) recorded" test -n "$line"
}

# drops_verdict <worker>...: the status on stdin gives every worker a read
# dropped-flow count of 0. Prints what it found.
drops_verdict() {
  python3 -c "
import json,sys
d=json.load(sys.stdin); want=sys.argv[1:]
drops=d.get('agentDroppedFlows') or {}; errs=d.get('agentMetricsErrors') or {}
bad=[w for w in want if w not in drops or drops[w]!=0 or w in errs]
print('agentDroppedFlows=%s agentMetricsErrors=%s' % (json.dumps(drops,sort_keys=True), json.dumps(errs,sort_keys=True)))
sys.exit(1 if bad or not want else 0)" "$@"
}
step1c() {
  local out rc
  out=$(q status | drops_verdict $(workers)); rc=$?
  note "1c: $out"
  check "(1c) under normal load every worker's recorder kept up (agentDroppedFlows 0, count read)" test "$rc" = 0
}

# restart_gap: the top answer on stdin has a "collector not running" gap.
restart_gap() { js "int(any(g['reason']=='collector not running' for g in d['gaps']))" | grep -q 1; }
restart_gap_since() { q "top?limit=1&from=$1&to=$(iso_ago -1)" | restart_gap; }

step2() {
  guest tf-a "echo x > /dev/udp/$B/5353"
  check "(2) one UDP datagram tf-a -> tf-b:5353 shows under tf-a" wait_for 90 has_row tf-a "$B" 5353 1
}

step3() {
  local m0 verdict
  guest tf-a "curl -sI --max-time 10 http://$B:8080/big.bin | grep -qi 'content-length: 104857600'" || { check "(3) tf-b serves the 100 MB file" false; return; }
  m0=$(iso_ago 0)
  guest tf-a "curl -s --limit-rate 1500K -o /dev/null http://$B:8080/big.bin"
  sleep 80
  # The query sums its window into one row per conversation, so read it a minute at a time.
  verdict=$(for i in 3 2 1 0; do
      f=$(iso_ago $i); t=$(iso_ago $((i - 1)))
      if [[ "$f" > "$m0" || "$f" == "$m0" ]]; then q "vm?namespace=$NS&name=tf-b&from=$f&to=$t"; echo; fi
    done | python3 -c "
import json,sys
b=p=m=0
for line in sys.stdin:
    if not line.strip(): continue
    rows=[r for r in json.loads(line)['rows'] if r['peer']=='$A' and r['servicePort']==8080 and r['proto']==6]
    bb=sum(r['bytesOut'] for r in rows); b+=bb; p+=sum(r['packetsOut'] for r in rows); m+=1 if bb>0 else 0
want=104857600+66*p
print('%d bytes, %d packets, %d minutes, want %d (within %.2f %%)' % (b,p,m,want,abs(b-want)*100.0/want if want else 100.0))
sys.exit(0 if m>=2 and want and abs(b-want)*100.0/want<=2 else 1)")
  local rc=$?
  note "3: $verdict"
  check "(3) 100 MB: bytes within 2 %, over 2 or more minutes" test "$rc" = 0
}

step4() {
  check "(4) no policy object selects tf-d (none in $NS)" test -z "$(k -n $NS get multi-networkpolicy,firewallpolicy -o name 2>/dev/null)"
  check "(4) tf-d, selected by no policy, still has rows" wait_for 90 has_row tf-d - -
}

# The vm query returns one summed row per conversation over the window it is
# given, stamped with the earliest minute. Two snapshots are only comparable
# over the same window, so snap_window fixes it once for a pair.
snap_window() { SNAP_FROM=$(iso_ago 25); SNAP_TO=$(iso_ago 2); }
# snap <file>: tf-b's rows over the fixed window, one line per row.
snap() {
  q "vm?namespace=$NS&name=tf-b&from=$SNAP_FROM&to=$SNAP_TO" | python3 -c "
import json,sys
d=json.load(sys.stdin)
for r in sorted(d['rows'], key=lambda r:(r['minute'],r['peer'],r['servicePort'],r['proto'])):
    print('%s|%s|%s|%s|%s|%s' % (r['minute'],r['peer'],r['servicePort'],r['proto'],r['bytesOut'],r['bytesIn']))" | sort > "$1"
}
lost_rows() { [ -s "$1" ] && [ -z "$(comm -23 "$1" "$2")" ]; }

step6() {
  local began
  snap_window
  snap "$WORK/snap-before-restart"
  began=$(iso_ago 1)
  k -n "$APP" rollout restart "$(collector_deploy)" >/dev/null
  k -n "$APP" rollout status "$(collector_deploy)" --timeout=300s >/dev/null
  sleep 15
  snap "$WORK/snap-after-restart"
  check "(6) collector restart: history from before is still shown" lost_rows "$WORK/snap-before-restart" "$WORK/snap-after-restart"
  check "(6) collector restart: shown as a \"collector not running\" gap" restart_gap_since "$began"
}

# step7d: the time to answer the longest window, recorded for ruling 25.
step7d() {
  local from to v r slow=0
  from=$(python3 -c "import datetime as t;print((t.datetime.now(t.timezone.utc)-t.timedelta(days=7)+t.timedelta(minutes=5)).strftime('%Y-%m-%dT%H:%M:%SZ'))")
  to=$(iso_ago -1)
  for v in tf-a tf-b tf-c tf-d; do
    r=$(slow_q "vm?namespace=$NS&name=$v&from=$from&to=$to")
    note "7d: 7-day query for $v: http ${r% *}, ${r#* } s"
    python3 -c "import sys;sys.exit(0 if float('${r#* }')<=20 else 1)" || slow=1
  done
  r=$(slow_q "top?limit=20&from=$from&to=$to")
  note "7d: 7-day top talkers query: http ${r% *}, ${r#* } s"
  python3 -c "import sys;sys.exit(0 if float('${r#* }')<=20 else 1)" || slow=1
  [ "$slow" = 0 ] || note "7d: a 7-day query took over 20 s: the plan gets an hourly roll-up task (ruling 25)"
  check "(7d) the 7-day query times are recorded" grep -q "^7d: 7-day top talkers query" "$RESULTS"
}

# cycle: off then on. Keep policy (Task 5): the claim and the history stay.
cycle() {
  local from_before pvc
  snap_window
  snap "$WORK/snap-before-cycle"
  from_before=$(status_field "['historyFrom']")
  pvc=$(collector_pvc)
  flows_switch false || { check "(cycle) switched off" false; return; }
  stop_forward
  check "(cycle) the store claim is kept while off" test "$(collector_pvc)" = "$pvc"
  check "(cycle) no collector Deployment while off" test -z "$(collector_deploy)"
  leftovers "(9) off"
  flows_switch true || { check "(cycle) switched on again" false; return; }
  k -n "$APP" rollout status "$(agent_ds)" --timeout=300s >/dev/null
  k -n "$APP" rollout status "$(collector_deploy)" --timeout=300s >/dev/null
  forward
  check "(cycle) the same claim is used again" test "$(collector_pvc)" = "$pvc"
  snap "$WORK/snap-after-cycle"
  check "(cycle) history from before the cycle is back" lost_rows "$WORK/snap-before-cycle" "$WORK/snap-after-cycle"
  check "(cycle) history starts at the same time" test "$(status_field "['historyFrom']")" = "$from_before"
}

# only_off_node <node|none>: keep the agent off one worker (or restore all).
agent_exclude() {
  if [ "$1" = none ]; then
    k -n "$APP" patch "$(agent_ds)" --type merge -p '{"spec":{"template":{"spec":{"affinity":null}}}}' >/dev/null
  else
    k -n "$APP" patch "$(agent_ds)" --type merge -p "{\"spec\":{\"template\":{\"spec\":{\"affinity\":{\"nodeAffinity\":{\"requiredDuringSchedulingIgnoredDuringExecution\":{\"nodeSelectorTerms\":[{\"matchExpressions\":[{\"key\":\"kubernetes.io/hostname\",\"operator\":\"NotIn\",\"values\":[\"$1\"]}]}]}}}}}}}" >/dev/null
  fi
}

step7() {
  local n; n=$(workers | head -1)
  agent_exclude "$n"
  check "(7) agent removed on $n: the console names $n as missing data within 4 minutes" wait_for 240 gap_names "$n"
  agent_exclude none
  k -n "$APP" rollout status "$(agent_ds)" --timeout=300s >/dev/null
}

block_rules() { # block|unblock <node>
  local ip svc
  ip=$(k -n "$APP" get pod -l app.kubernetes.io/component=flow-collector -o jsonpath='{.items[0].status.podIP}')
  svc=$(k -n "$APP" get svc -l app.kubernetes.io/component=flow-collector -o jsonpath='{.items[0].spec.clusterIP}')
  if [ "$1" = block ]; then
    echo "$2" > "$WORK/blocked-node"
    # A host-network agent reaches the collector by its Service address or, after
    # OVN's load balancer, its pod address; drop both. A NetworkPolicy cannot do
    # this: it only allows, and it cannot single out one worker's host network.
    node_sh_v "$2" "for a in $ip $svc; do iptables -I OUTPUT -p tcp -d \$a --dport 9999 -m comment --comment $BLOCK_TAG -j DROP; done"
    [ "$(rules_on "$2")" -gt 0 ] 2>/dev/null
  else
    unblock "$2"
  fi
}
# rules_on <node>: how many of this script's iptables rules the worker holds.
rules_on() { node_sh_v "$1" "iptables -S OUTPUT | grep -c -- $BLOCK_TAG || true" | tail -1 | tr -d ' \r'; }
# unblock <node>: remove the rules, then read back that none are left.
unblock() {
  node_sh_v "$1" "iptables -S OUTPUT | grep -- '--comment $BLOCK_TAG' | sed 's/^-A/-D/' | while read -r r; do iptables \$r; done; true"
  [ "$(rules_on "$1")" = 0 ]
}
# restore_state: undo what check does to the cluster (the block, the agent changes).
restore_state() {
  local n
  if [ -f "$WORK/blocked-node" ]; then
    n=$(cat "$WORK/blocked-node")
    if unblock "$n"; then rm -f "$WORK/blocked-node"; else check "the iptables block on $n is removed" false; fi
  fi
  if [ -n "$(agent_ds)" ]; then
    agent_exclude none
    k -n "$APP" patch "$(agent_ds)" --type merge -p '{"spec":{"template":{"spec":{"nodeSelector":{"flows-e2e-off":null}}}}}' >/dev/null
  fi
}

step7b() {
  local n
  if [ "$(workers | wc -l | tr -d ' ')" -lt 2 ]; then check "(7b) needs at least 2 workers" false; return; fi
  n=$(workers | tail -1)
  if block_rules block "$n"; then
    check "(7b) path from $n to the collector blocked: the console names $n within 4 minutes" wait_for 240 gap_names "$n"
  else
    check "(7b) the iptables block was put on $n" false
  fi
  if unblock "$n"; then rm -f "$WORK/blocked-node"; check "(7b) the block on $n is removed" true; else check "(7b) the block on $n is removed" false; fi
}

step8() {
  if [ -z "${CLOUD_LOGS_ENDPOINT:-}" ] || [ -z "${CLOUD_LOGS_KEY_SECRET:-}" ]; then
    echo "SKIP  (8) Cloud Logs: CLOUD_LOGS_ENDPOINT or CLOUD_LOGS_KEY_SECRET is not set"
    return
  fi
  if ! k -n "$APP" get secret "$CLOUD_LOGS_KEY_SECRET" >/dev/null 2>&1; then
    echo "SKIP  (8) Cloud Logs: Secret $CLOUD_LOGS_KEY_SECRET is not in $APP"
    return
  fi
  flows_switch true --set flowMonitoring.cloudLogs.enabled=true --set "flowMonitoring.cloudLogs.endpoint=$CLOUD_LOGS_ENDPOINT" \
    --set "flowMonitoring.cloudLogs.apiKeySecret=$CLOUD_LOGS_KEY_SECRET" || { check "(8) Cloud Logs switched on" false; return; }
  k -n "$APP" rollout status "$(collector_deploy)" --timeout=300s >/dev/null
  forward
  guest tf-a "curl -s -o /dev/null --max-time 8 http://$B:8080/"
  check "(8) a per-minute row was sent to Cloud Logs" wait_for 240 sh -c "curl -sk -H @'$WORK/hdr' https://localhost:$PORT/api/v1/flows/status | python3 -c \"import json,sys;c=json.load(sys.stdin)['cloudLogs'];sys.exit(0 if c['enabled'] and not c['lastSend'].startswith('0001') else 1)\""
  check "(8) no Cloud Logs batch dropped" test "$(status_field "['cloudLogs']['dropped']")" = 0
  flows_switch true --set flowMonitoring.cloudLogs.enabled=false || echo "Cloud Logs not switched off"
  k -n "$APP" rollout status "$(collector_deploy)" --timeout=300s >/dev/null
  forward
}

# ---- step 5: the agent's cost --------------------------------------------------
agent_off() {
  k -n "$APP" patch "$(agent_ds)" --type merge -p '{"spec":{"template":{"spec":{"nodeSelector":{"flows-e2e-off":"true"}}}}}' >/dev/null
  wait_for 180 sh -c "[ -z \"\$(oc --context '$CTX' -n '$APP' get pods -l app.kubernetes.io/component=flow-agent -o name)\" ]"
}
agent_on() {
  k -n "$APP" patch "$(agent_ds)" --type merge -p '{"spec":{"template":{"spec":{"nodeSelector":{"flows-e2e-off":null}}}}}' >/dev/null
  k -n "$APP" rollout status "$(agent_ds)" --timeout=300s >/dev/null
}
# measure <workload>: one run, one number (Mbit/s, or I/O a second for fio).
# retry3 <command...>: up to three tries, ten seconds apart (the one iperf3 server may still be busy).
retry3() { local i; for i in 1 2 3; do "$@" 2>/dev/null && return 0; sleep 10; done; return 1; }
# iperf_json <iperf3 command> <python expression on d>: run iperf3 in tf-a and summarize its JSON inside the
# guest, so only one number crosses the guest agent (32 streams give megabytes, which it does not carry
# reliably). When it gives no number, keep what it said in $WORK/measure-fail.log.
iperf_json() {
  local out err; err=$(mktemp)
  out=$(on tf-a "$1 | python3 -c 'import json,sys;d=json.load(sys.stdin);print($2)'" 2>"$err")
  if printf '%s' "$out" | python3 -c 'import sys;float(sys.stdin.read())' 2>/dev/null; then
    rm -f "$err"; printf '%s\n' "$out"; return 0
  fi
  printf '%s: %s %s\n' "$1" "$(printf '%s' "$out" | head -c 300)" "$(head -c 200 "$err")" >> "$WORK/measure-fail.log"
  rm -f "$err"; return 1
}
iperf_tcp() { iperf_json "iperf3 -c $B -t 30 -J" 'round(d["end"]["sum_received"]["bits_per_second"]/1e6,1)'; }
iperf_udp() { iperf_json "iperf3 -c $B -u -l 128 -b 2G -t 30 -J" 'round(d["end"]["sum"]["bits_per_second"]/1e6,2)'; }
iperf_p32() { iperf_json "iperf3 -c $B -P 32 -t 30 -J" 'round(d["end"]["sum_received"]["bits_per_second"]/1e6,1)'; }
# fio prints a "note:" line before its JSON when the engine caps the queue depth; take the JSON only.
fio_iops() { on tf-a "fio --name=t --filename=/var/tmp/fio.dat --size=1G --rw=randrw --bs=4k --iodepth=16 --ioengine=libaio --direct=1 --runtime=60 --time_based --output-format=json" | sed -n '/^{/,$p' | js "round(d['jobs'][0]['read']['iops']+d['jobs'][0]['write']['iops'])"; }
measure() {
  case $1 in
    tcp)  retry3 iperf_tcp ;;
    udp)  retry3 iperf_udp ;;
    p32)  retry3 iperf_p32 ;;
    fio)  retry3 fio_iops ;;
  esac
}

step5() {
  local round state w v loads="${T22_LOADS:-tcp udp p32}"
  rm -f "$WORK"/cost.*
  local stop=0
  if [ "${T22_STORAGE_WINDOW_AGREED:-}" = 1 ]; then
    [ -n "${T22_LOADS:-}" ] || loads="$loads fio"
    echo "ASK  (5) fio writes to a VM disk on Ceph for 4 minutes in total. T22_STORAGE_WINDOW_AGREED=1 says a quiet storage window is agreed with any session running fio on prod."
  else
    echo "SKIP  (5) fio: set T22_STORAGE_WINDOW_AGREED=1 after agreeing a quiet storage window with other sessions on prod storage"
  fi
  for round in 1 2 3 4; do
    for state in on off; do
      if [ "$state" = on ]; then agent_on; else agent_off; fi
      sleep 20
      for w in $loads; do
        v=$(measure $w)
        [ -n "$v" ] && echo "$v" >> "$WORK/cost.$w.$state"
        echo "  run $round, agent $state, $w: ${v:-FAILED}"
      done
      if [ "$state" = on ] && [ "$round" = 1 ]; then
        note "5: agent CPU and memory with traffic: $(k -n "$APP" adm top pods -l app.kubernetes.io/component=flow-agent --no-headers 2>/dev/null | tr '\n' ';')"
      fi
    done
  done
  agent_on
  for w in $loads; do
    touch "$WORK/cost.$w.on" "$WORK/cost.$w.off"
    v=$(python3 -c "
import statistics as s,sys
on=[float(x) for x in open('$WORK/cost.$w.on')]; off=[float(x) for x in open('$WORK/cost.$w.off')]
if len(on) < 3 or len(off) < 3:
    print('not measured enough: %d runs with the agent on, %d off, need 3 of 4 each' % (len(on),len(off))); sys.exit(2)
mo,mf=s.median(on),s.median(off)
drop=(mf-mo)*100.0/mf if mf else 100.0
print('median off %g, on %g, drop %.2f %% (%d on, %d off)' % (mf,mo,drop,len(on),len(off)))
sys.exit(0 if mf>0 and drop<=5 else 1)")
    local rc=$?
    note "5 $w: $v"
    case $rc in
      2) check "(5) $w: measured at least 3 times with the agent on and off" false ;;
      *) check "(5) $w: median drop with the agent on is 5 % or less" test "$rc" = 0
         [ "$rc" = 0 ] || stop=1 ;;
    esac
  done
  [ "$stop" = 0 ] || echo "STOP: a drop over 5 % means do not ship. Run down, keep these numbers, report to the owner (owner ruling, decision 10)."
}

# want <step>: T22_ONLY (a space-separated list of step names) limits a rerun to those steps.
want() {
  [ -z "${T22_ONLY:-}" ] && return 0
  case " $T22_ONLY " in *" $1 "*) return 0;; esac
  return 1
}
verify() {
  [ -n "$(gw_fip)" ] || { echo "run up first"; exit 2; }
  trap 'stop_forward; trap - INT TERM RETURN' RETURN
  trap 'restore_state; stop_forward; exit 130' INT TERM
  forward
  [ "$(http_code status)" = 200 ] || { echo "the flows status call does not answer 200: is flow monitoring on?"; exit 1; }
  local s
  for s in step1 step1b step1c step2 step3 step4 step6 step7d cycle step7 step7b step8 step5; do
    want $s && $s
  done
  check "no measured command targets a pod-network address (10.128 or 172.23)" no_pod_targets
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

# ---- down --------------------------------------------------------------------
down() {
  local n mine=0
  stop_forward
  restore_state
  if [ -f "$ON_RECORD" ]; then
    mine=1
    if flows_switch false --set flowMonitoring.cloudLogs.enabled=false; then rm -f "$ON_RECORD"; else check "the chart is switched back to off" false; fi
  else
    echo "this run did not switch flow monitoring on: the chart is left as it is"
  fi
  "$HERE/traceflow.sh" down || check "traceflow.sh down removed everything" false
  if [ "$mine" = 1 ]; then leftovers "down"; else echo "SKIP  down: leftovers (any agent belongs to someone else)"; fi
  for n in $(workers); do rm -f "$WORK/bpf-before.$n"; done
  echo "the store claim $(collector_pvc) stays until an admin deletes it"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

case "${1:-}" in up|check|down|all) guard ;; esac
case "${1:-}" in
  up) up ;;
  check) verify ;;
  down) down ;;
  all)
    finish() { local rc=$?; trap - EXIT; down || { [ "$rc" != 0 ] || rc=1; }; exit "$rc"; }
    release_ok || exit 1
    trap finish EXIT; up && verify ;;
  *) echo "usage: $0 up|check|down|all"; exit 2 ;;
esac
