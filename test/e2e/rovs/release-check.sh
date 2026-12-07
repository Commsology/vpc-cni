#!/bin/bash
# Release check: runs the whole live suite in order, unattended, and prints one table.
#
#   CTX=<cluster>/<id>/admin CLUSTER_ID=… VPC_ID=… RG_ID=… PGW_ID=… test/e2e/rovs/release-check.sh
#
# Order: precheck.sh, run.sh up, run.sh check, security.sh, run.sh down, ha.sh, onetoone.sh, vpn.sh, tenants.sh,
# firewall-gate.sh, lb-gate.sh and, when COS_INSTANCE_ID is set, flowlog-gate.sh; then, when ZONE is set,
# traceflow.sh, flows.sh, gwroute.sh, vpn-gateway.sh and, when DR_ENV is set, multisite-dns.sh and
# multisite-console.sh, multisite-onedef.sh, multisite-full.sh and, when UNTAGGED_TGW is set,
# multisite-negative.sh.
# Each step has its own log in LOG_DIR. A failed step does not stop the run, so one
# run shows every problem. Two exceptions: a failed precheck stops everything, and a
# failed `run.sh up` skips `check` and `security.sh`. `run.sh down` always runs once
# `up` has started, also after Ctrl-C. After each teardown step the run looks for
# leftovers, and a step that leaves any behind fails.
#
# Variables (besides the ones in README.md):
#   SKIP="lb-gate firewall-gate"   labels to leave out
#   STEP_TIMEOUT=7200              seconds before one step is killed
#   LOG_DIR=…                      where the step logs go (default: a new temp directory)
#   COS_INSTANCE_ID=…              adds the flow log gate
#   ZONE=eu-de-3                   adds traceflow, flows, gwroute and vpn-gateway (skipped when unset)
#   DR_ENV=<file>                  adds the multi-site steps (the second site's env file)
#   UNTAGGED_TGW=<id>              adds multisite-negative (a Transit Gateway without this cluster's tag)
#   T12_CIDR=10.250.3.192/26       the DNS scenario's uplink block (default shown)
#   FW_NET=10.250.3                the firewall gate's /26 (default shown)
#   LB_CIDR=10.250.3.192/28        the load balancer gate's /28 (default shown; 10.250.1.0/24 belongs to another team)
#   T11_CRASH_NODE=<worker>        lets ha.sh crash this worker (T11b); leave unset on a shared cluster
#
# It takes 2 to 3 hours and creates billable public addresses until each teardown ends.
# Do not start it while another test run is using the cluster.
# release-check.test.sh checks this script with stub steps and needs no cluster.
set -u
cd "$(dirname "$0")" || exit 2

: "${SUITE_DIR:=$PWD}"
: "${STEP_TIMEOUT:=7200}"
: "${SKIP:=}"
: "${LOG_DIR:=$(mktemp -d "${TMPDIR:-/tmp}/release-check.XXXXXX")}"
mkdir -p "$LOG_DIR"

for v in CTX CLUSTER_ID VPC_ID RG_ID PGW_ID; do
  [ -n "${!v:-}" ] || { echo "set $v (see README.md)"; exit 2; }
done
export CTX CLUSTER_ID VPC_ID RG_ID PGW_ID

# 10.250.2.0/24 belongs to another team's subnet (vsrx-north-subnet) on the shared
# cluster, so the suite defaults that sit in it move to 10.250.3.0/24. Override with
# T12_CIDR and FW_NET when the free blocks are elsewhere.
: "${T12_CIDR:=10.250.3.192/26}" "${FW_NET:=10.250.3}" "${LB_CIDR:=10.250.3.192/28}"
export T12_CIDR LB_CIDR
[ -z "${T11_CRASH_NODE:-}" ] || export T11_CRASH_NODE

LAST_RC=0
LABELS=(); RESULTS=(); NOTES=(); SECS=()
N=0

# leftovers: names of test objects still in the VPC or the cluster.
leftovers() {
  if [ -n "${LEAK_CMD:-}" ]; then bash -c "$LEAK_CMD" 2>&1; return; fi
  {
    for what in floating-ips subnets virtual-network-interfaces public-address-ranges load-balancers; do
      ibmcloud is "$what" --output json 2>/dev/null | python3 -c '
import json,sys
for x in json.load(sys.stdin):
    n=x.get("name","")
    if n.startswith(("nrt-e2e","tf-e2e","fw-proof","lb-proof","fl-proof")): print(sys.argv[1], n)' "$what" \
        || echo "could not list $what"
    done
    oc --context "$CTX" get ns -o name 2>/dev/null | sed 's|namespace/||' | grep -E '^(nrt-e2e|tf-e2e|fw-proof|lb-proof|fl-proof)' | sed 's/^/namespace /'
  } 2>&1
}

# timed <seconds> <command...>: run a command, kill it when the time is up. Exit 124 on timeout.
timed() {
  local limit=$1; shift
  "$@" &
  local pid=$!
  ( sleep "$limit"; touch "$LOG_DIR/.timeout.$pid"; kill -TERM "$pid" 2>/dev/null; pkill -TERM -P "$pid" 2>/dev/null ) &
  local dog=$!
  wait "$pid"; local rc=$?
  kill "$dog" 2>/dev/null; wait "$dog" 2>/dev/null
  if [ -e "$LOG_DIR/.timeout.$pid" ]; then rm -f "$LOG_DIR/.timeout.$pid"; return 124; fi
  return $rc
}

record() { # <label> <PASS|FAIL|SKIP> <note> <seconds>
  LABELS+=("$1"); RESULTS+=("$2"); NOTES+=("$3"); SECS+=("$4")
}

skipped() { case " $SKIP " in *" $1 "*) return 0 ;; esac; return 1; }

# step <label> <leak-check: yes|no> <script> [args…]. Sets LAST to PASS, FAIL or SKIP.
step() {
  local label=$1 leakcheck=$2 script=$3; shift 3
  N=$((N + 1))
  local log; log=$(printf '%s/%02d-%s.log' "$LOG_DIR" "$N" "$label")
  if skipped "$label"; then record "$label" SKIP "listed in SKIP" 0; LAST=SKIP; return; fi
  echo ">> $label"
  local t0=$SECONDS note="" rc
  timed "$STEP_TIMEOUT" "$SUITE_DIR/$script" "$@" > "$log" 2>&1
  rc=$?
  local counts failed
  counts=$(grep -aE '^== (result|down): [0-9]+ passed, [0-9]+ failed' "$log" | tail -1 | sed -E 's/^== [a-z]+: //')
  failed=$(echo "$counts" | sed -nE 's/.*, ([0-9]+) failed/\1/p')
  LAST=PASS; LAST_RC=$rc
  if [ "$rc" = 124 ]; then LAST=FAIL; note="timed out after ${STEP_TIMEOUT}s"
  elif [ "$rc" != 0 ]; then LAST=FAIL; note="exit $rc${counts:+, $counts}"
  elif [ -n "$failed" ] && [ "$failed" != 0 ]; then LAST=FAIL; note="$counts"
  else note="$counts"; fi
  if [ "$leakcheck" = yes ]; then
    local left; left=$(leftovers)
    if [ -n "$left" ]; then
      LAST=FAIL; note="${note:+$note; }leftovers: $(echo "$left" | head -3 | tr '\n' ',' | sed 's/,$//')"
      echo "leftovers after $label:"; echo "$left" | head -20
    fi
  fi
  record "$label" "$LAST" "$note" $((SECONDS - t0))
}

skip_step() { N=$((N + 1)); record "$1" SKIP "$2" 0; }

table() {
  echo
  printf '%-18s %-6s %6s  %s\n' STEP RESULT SECS NOTE
  local i bad=0
  for i in "${!LABELS[@]}"; do
    printf '%-18s %-6s %6s  %s\n' "${LABELS[$i]}" "${RESULTS[$i]}" "${SECS[$i]}" "${NOTES[$i]}"
    [ "${RESULTS[$i]}" = FAIL ] && bad=1
  done
  echo "logs: $LOG_DIR"
  if [ $bad = 0 ]; then echo "RESULT: PASS"; else echo "RESULT: FAIL"; fi
  return $bad
}

UP_STARTED=0
DOWN_DONE=0
down() {
  [ $UP_STARTED = 1 ] && [ $DOWN_DONE = 0 ] || return 0
  DOWN_DONE=1
  step down yes run.sh down
}

on_signal() {
  echo "interrupted: tearing down"
  pkill -TERM -P $$ 2>/dev/null
  down
  table
  exit 1
}
trap on_signal INT TERM

echo "release check against $CTX, logs in $LOG_DIR"

step precheck no precheck.sh
if [ "$LAST" = FAIL ]; then table; exit 1; fi

UP_STARTED=1
step up no run.sh up
# Exit 2 means the script refused to start (a block in use, a variable missing):
# nothing was created, so there is nothing to tear down.
[ "$LAST_RC" = 2 ] && DOWN_DONE=1
if [ "$LAST" = FAIL ]; then
  skip_step check "up failed"
  skip_step security "up failed"
else
  step check no run.sh check
  step security no security.sh
fi
if [ "$DOWN_DONE" = 1 ] && [ "$LAST_RC" = 2 ]; then skip_step down "up refused to start, nothing to remove"; else down; fi

step ha yes ha.sh all
step onetoone yes onetoone.sh all
step vpn yes vpn.sh all
step tenants yes tenants.sh all
NET=$FW_NET step firewall-gate yes firewall-gate.sh all
step lb-gate yes lb-gate.sh all
if [ -n "${COS_INSTANCE_ID:-}" ]; then
  export COS_INSTANCE_ID
  step flowlog-gate yes flowlog-gate.sh all
fi

# The later scenarios (T19 traceflow, T22 flows, T21 gateway route, T20 VPN gateway) read
# their settings from an env file; the run makes one from the variables above and ZONE.
# With DR_ENV set (the env file of the second site) the multi-site steps run too.
if [ -n "${ZONE:-}" ]; then
  if [ -z "${PROD_ENV:-}" ]; then
    PROD_ENV=$LOG_DIR/site.env
    : > "$PROD_ENV"
    for v in CTX CLUSTER_ID VPC_ID PGW_ID RG_ID ZONE KUBECONFIG IBMCLOUD_HOME; do
      [ -n "${!v:-}" ] && printf 'export %s=%q\n' "$v" "${!v}" >> "$PROD_ENV"
    done
  fi
  export PROD_ENV
  step traceflow yes traceflow.sh all
  step flows yes flows.sh all
  step gwroute yes gwroute.sh all
  step vpn-gateway yes vpn-gateway.sh all
  if [ -n "${DR_ENV:-}" ]; then
    export DR_ENV
    step multisite-dns yes multisite-dns.sh all
    step multisite-console yes multisite-console.sh all
    step multisite-onedef yes multisite-onedef.sh all
    step multisite-full yes multisite-full.sh all
    if [ -n "${UNTAGGED_TGW:-}" ]; then
      export UNTAGGED_TGW
      step multisite-negative yes multisite-negative.sh all
    else
      skip_step multisite-negative "set UNTAGGED_TGW to run this step"
    fi
  fi
else
  for s in traceflow flows gwroute vpn-gateway; do skip_step "$s" "set ZONE to run this step"; done
fi

table
exit $?
