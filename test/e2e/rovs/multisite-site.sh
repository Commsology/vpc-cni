#!/bin/bash
# Scenario T14c: the operators swap the link. Two VPCSite objects, one per cluster,
# move the shared range NET from one site to the other on the Transit Gateway
# (spec 2026-10-19-multi-site-prod-dr-design.md, plan 2026-10-26-multi-site-1).
#
#   PROD_ENV=<file> DR_ENV=<file> test/e2e/rovs/multisite-site.sh [up|check|down]
#
# Each env file exports the settings multisite-link.sh needs for that site (SITE, CTX,
# CLUSTER_ID, VPC_ID, RG_ID, PGW_ID, ZONE, TGW_ID, TGW_CONN) and KUBECONFIG if needed.
#
# up:    route report baseline; VPCSite prod Active and dr Standby (epoch 1); wait for
#        dr's own deny; then multisite-link.sh up and check at both sites.
# check: NET routes to prod only; swap to dr (epoch 2) and time it; NET routes to dr
#        only; no route report during the swap lists both; swap back (epoch 3).
# down:  multisite-link.sh down at both sites; delete both VPCSite objects; remove the
#        test filters by hand (the operator leaves them on purpose); the route report
#        must match the baseline.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${PROD_ENV:?file with the prod site settings}" "${DR_ENV:?file with the dr site settings}"
NET=${NET:-10.254.10.0/24}
# OBJ is the VPCSite this script makes. It never touches another one.
OBJ=nrt-e2e-ms
SWAP_LIMIT=${SWAP_LIMIT:-600}
site_var() { (. "$1"; eval "echo \"\$$2\""); }
CTX_PROD=$(site_var "$PROD_ENV" CTX)
CTX_DR=$(site_var "$DR_ENV" CTX)
CONN_PROD=$(site_var "$PROD_ENV" TGW_CONN)
CONN_DR=$(site_var "$DR_ENV" TGW_CONN)
TGW_ID=$(site_var "$PROD_ENV" TGW_ID)
export KUBECONFIG=$( (. "$PROD_ENV"; echo "${KUBECONFIG:-}") ):$( (. "$DR_ENV"; echo "${KUBECONFIG:-}") )
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/multisite-site}
mkdir -p "$WORK" && chmod 700 "$WORK"

link() { (. "$1"; "$HERE/multisite-link.sh" "$2"); }
kc() { local c=$1; shift; oc --context "$c" "$@"; }

# site <ctx> <name> <state> <epoch> <own conn> <peer conn>: apply this cluster's VPCSite.
site() {
  kc "$1" apply -f - >/dev/null <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCSite
metadata: {name: $OBJ}
spec:
  name: $2
  state: $3
  epoch: $4
  link:
    transitGatewayID: $TGW_ID
    connectionID: $5
    peerConnectionID: $6
    sharedPrefixes: ["$NET"]
EOF
}
prod_site() { site "$CTX_PROD" prod "$1" "$2" "$CONN_PROD" "$CONN_DR"; }
dr_site() { site "$CTX_DR" dr "$1" "$2" "$CONN_DR" "$CONN_PROD"; }
status() { kc "$1" get vpcsite "$OBJ" -o jsonpath="$2" 2>/dev/null; }
settled() { [ "$(status "$1" '{.status.epoch}/{.status.phase}')" = "$2/Ready" ]; }

# report <name>: take a route report, save it as <name>.json and <name>.routes
# (one "connection-id prefix" line per route).
report() {
  local id st
  id=$(ibmcloud tg route-report-create "$TGW_ID" --output json | jq -r .id) || return 1
  for _ in $(seq 1 60); do
    st=$(ibmcloud tg route-report "$TGW_ID" "$id" --output json | tee "$WORK/$1.json" | jq -r .status)
    [ "$st" = complete ] && break
    sleep 3
  done
  [ "$st" = complete ] || return 1
  jq -r '.connections[] | .id as $c | (.routes // [])[] | "\($c) \(.prefix)"' "$WORK/$1.json" | sort > "$WORK/$1.routes"
}
# routes_to <name> <conn>: the report lists NET under that connection only.
routes_to() {
  [ "$(awk -v n="$NET" '$2 == n {print $1}' "$WORK/$1.routes" | sort -u)" = "$2" ]
}
not_denies() { ! denies "$1"; }
denies() {
  ibmcloud tg prefix-filters "$TGW_ID" "$1" --output json 2>/dev/null |
    jq -e --arg n "$NET" '[(if type=="array" then . else .prefix_filters end)[] | select(.prefix==$n and .action=="deny")] | length > 0' >/dev/null
}

# swap <tag> <new active ctx> <epoch>: set both sites at the same second, time the
# new Active site until it is Ready, and take route reports all the way through.
swap() {
  local tag=$1 to=$2 epoch=$3 start end n=0
  rm -f "$WORK/$tag-stop"
  ( while [ ! -f "$WORK/$tag-stop" ]; do n=$((n + 1)); report "$tag-during-$n" || sleep 10; done ) &
  local watcher=$!
  start=$SECONDS
  local other
  if [ "$to" = dr ]; then prod_site Standby "$epoch" & other=$!; dr_site Active "$epoch"
  else dr_site Standby "$epoch" & other=$!; prod_site Active "$epoch"; fi
  wait "$other"
  local ctx=$CTX_DR; [ "$to" = prod ] && ctx=$CTX_PROD
  wait_for "$SWAP_LIMIT" settled "$ctx" "$epoch"
  end=$SECONDS
  touch "$WORK/$tag-stop"; wait "$watcher"
  # check hides output, so the time goes to a file.
  echo "swap to $to: $((end - start)) s ($(status "$ctx" '{.status.lastActivation.seconds}') s deny to open)" > "$WORK/$tag.time"
  [ $((end - start)) -lt "$SWAP_LIMIT" ]
}
# never_both <tag>: no route report taken during the swap lists NET under both connections.
never_both() {
  local f
  for f in "$WORK/$1"-during-*.routes; do
    [ -f "$f" ] || continue
    [ "$(awk -v n="$NET" '$2 == n {print $1}' "$f" | sort -u | wc -l)" -le 1 ] || { echo "both in $f"; return 1; }
  done
}

dr_denies_own() { status "$CTX_DR" '{.status.link.deniedOwn}' | grep -qF "$NET"; }

up() {
  report baseline || { echo "no baseline route report"; exit 1; }
  prod_site Active 1
  dr_site Standby 1
  check "dr denies $NET on its own connection" wait_for 300 dr_denies_own
  check "prod is Ready at epoch 1" wait_for 300 settled "$CTX_PROD" 1
  check "dr is Ready at epoch 1" wait_for 300 settled "$CTX_DR" 1
  link "$PROD_ENV" up && link "$PROD_ENV" check
  link "$DR_ENV" up && link "$DR_ENV" check
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

verify() {
  report a
  check "(a) report: $NET routes to prod only" routes_to a "$CONN_PROD"
  check "(b) swap to dr, epoch 2" swap to-dr dr 2
  cat "$WORK/to-dr.time"
  report c
  check "(c) report: $NET routes to dr only" routes_to c "$CONN_DR"
  check "(c) prod connection denies $NET" denies "$CONN_PROD"
  check "(c) dr connection does not deny $NET" not_denies "$CONN_DR"
  check "(d) no report during the swap lists both" never_both to-dr
  check "(e) swap back to prod, epoch 3" swap to-prod prod 3
  cat "$WORK/to-prod.time"
  report e
  check "(e) report: $NET routes to prod only" routes_to e "$CONN_PROD"
  check "(e) dr connection denies $NET" denies "$CONN_DR"
  check "(e) no report during the swap back lists both" never_both to-prod
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

matches_baseline() { report after && diff -q "$WORK/baseline.routes" "$WORK/after.routes"; }

down() {
  link "$PROD_ENV" down
  link "$DR_ENV" down
  kc "$CTX_PROD" delete vpcsite "$OBJ" --ignore-not-found >/dev/null
  kc "$CTX_DR" delete vpcsite "$OBJ" --ignore-not-found >/dev/null
  local c f
  for c in "$CONN_PROD" "$CONN_DR"; do
    for f in $(ibmcloud tg prefix-filters "$TGW_ID" "$c" --output json 2>/dev/null |
      jq -r --arg n "$NET" '(if type=="array" then . else .prefix_filters end)[] | select(.prefix==$n) | .id'); do
      ibmcloud tg prefix-filter-delete "$TGW_ID" "$c" "$f" -f >/dev/null || echo "filter $f on $c not deleted"
    done
  done
  # Filter changes take up to about 70 s to show in a route report.
  check "route report matches the baseline" wait_for 300 matches_baseline
  diff "$WORK/baseline.routes" "$WORK/after.routes" | head -20
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

# guard: refuse a range outside the test range, and any VPCSite this script did
# not make: a real site's object would be overwritten, and down removes every
# filter for NET on both connections.
guard() {
  case "$NET" in
    10.254.*) ;;
    *) echo "NET $NET is outside the test range 10.254.0.0/16"; exit 2 ;;
  esac
  local c other
  for c in "$CTX_PROD" "$CTX_DR"; do
    other=$(kc "$c" get vpcsite -o name 2>/dev/null | grep -v "/$OBJ\$")
    [ -z "$other" ] || { echo "$c has a VPCSite this script did not make: $other"; exit 2; }
  done
}

case "${1:-}" in up|check|down) guard ;; esac
case "${1:-}" in
  up) up ;;
  check) verify ;;
  down) down ;;
  *) echo "usage: $0 up|check|down"; exit 2 ;;
esac
