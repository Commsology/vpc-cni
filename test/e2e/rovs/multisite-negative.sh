#!/bin/bash
# Scenario T14e: the site refuses what it must refuse (spec
# 2026-10-19-multi-site-prod-dr-design.md, test T14e).
#
#   DR_ENV=<file> UNTAGGED_TGW=<Transit Gateway ID> test/e2e/rovs/multisite-negative.sh [up|check|down|all]
#
# DR_ENV exports CTX, TGW_ID, TGW_CONN and, if needed, KUBECONFIG and IBMCLOUD_HOME. The
# cluster's operator runs with site.name dr. UNTAGGED_TGW is an existing Transit Gateway
# that does NOT carry this cluster's tag (rovs-cluster:<cluster id>), so the operator
# must refuse to change it. The VPCSite names made-up connection IDs, so even a wrong
# guess about the tag cannot change a filter on a real connection.
#
# up:    VPCSite ms-neg-e2e (name dr, Standby, epoch 1) whose link names UNTAGGED_TGW.
# check: (1) the site is Blocked and says the gateway does not carry the tag;
#        (2) no prefix filter on the real gateway changed;
#        (3) hack/sitecheck refuses a rendering where a guest address changes
#            (the testdata/guestip pair), and accepts the good pair.
# down:  delete the VPCSite; no VPCSite is left.
# all:   up, check and down; down runs even when a step fails midway.
#
# Nothing is created in a VPC and nothing bills.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${DR_ENV:?file with the dr site settings}" "${UNTAGGED_TGW:?an existing Transit Gateway without the tag of this cluster}"
. "$DR_ENV"
: "${CTX:?}" "${TGW_ID:?}" "${TGW_CONN:?}"
# OBJ is the VPCSite this script makes. It never touches another one.
OBJ=ms-neg-e2e
NET=${NET:-10.254.80.0/24}
REPO=$(cd "$HERE/../../.." && pwd)
TESTDATA=${TESTDATA:-$REPO/hack/sitecheck/testdata}
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/multisite-negative}
mkdir -p "$WORK" && chmod 700 "$WORK"

phase() { k get vpcsite $OBJ -o jsonpath='{.status.phase}' 2>/dev/null; }
readiness() { k get vpcsite $OBJ -o jsonpath='{.status.readiness}' 2>/dev/null; }
blocked() { [ "$(phase)" = Blocked ]; }
says_untagged() { readiness | grep -q "does not carry the tag"; }
# filters: the real gateway's prefix filters on our connection, as one sorted line each.
filters() {
  ibmcloud tg prefix-filters "$TGW_ID" "$TGW_CONN" --output json 2>/dev/null |
    jq -r '(if type=="array" then . else .prefix_filters end)[] | "\(.id) \(.prefix) \(.action)"' | sort
}
# readable: can the operator's identity read the untagged gateway? Without that, the
# operator cannot tell it lacks the tag, so case (1) says nothing about the tag.
readable() { ibmcloud tg gateway "$UNTAGGED_TGW" --output json >/dev/null 2>&1; }
sitecheck() { ( cd "$REPO" && go run ./hack/sitecheck "prod=$1" "dr=$2" ); }

up() {
  [ "$UNTAGGED_TGW" != "$TGW_ID" ] || { echo "UNTAGGED_TGW is this site's own Transit Gateway"; exit 2; }
  filters > "$WORK/filters.before"
  k apply -f - >/dev/null <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCSite
metadata: {name: $OBJ}
spec:
  name: dr
  state: Standby
  epoch: 1
  link:
    transitGatewayID: $UNTAGGED_TGW
    connectionID: ms-neg-e2e-own
    peerConnectionID: ms-neg-e2e-peer
    sharedPrefixes: ["$NET"]
EOF
}

unchanged() { filters | diff -q "$WORK/filters.before" - >/dev/null; }
sitecheck_good() { sitecheck "$TESTDATA/good/prod.yaml" "$TESTDATA/good/dr.yaml"; }
sitecheck_bad() {
  local out
  out=$(sitecheck "$TESTDATA/guestip/prod.yaml" "$TESTDATA/guestip/dr.yaml") && return 1
  grep -q "differs" <<<"$out"
}

verify() {
  [ -f "$WORK/filters.before" ] || { echo "run up first"; exit 2; }
  check "(1) the site is Blocked" wait_for 300 blocked
  if readable; then
    check "(1) it says the Transit Gateway does not carry the cluster tag" says_untagged
  else
    skip "(1) it says the Transit Gateway does not carry the cluster tag" "the identity in use cannot read $UNTAGGED_TGW; grant an IAM read role on a Transit Gateway that lacks the cluster tag (rovs-cluster:<cluster id>) and set UNTAGGED_TGW to it"
  fi
  echo "  readiness: $(readiness)"
  check "(2) no prefix filter changed on the real gateway" unchanged
  check "(3) sitecheck accepts the good pair" sitecheck_good
  check "(3) sitecheck refuses a changed guest address" sitecheck_bad
  echo "passed $PASSED, failed $FAILED, skipped $SKIPPED"
  [ "$FAILED" = 0 ]
}

none_left() { [ -z "$(k get vpcsite -o name 2>/dev/null | grep "/$OBJ\$")" ]; }
down() {
  k delete vpcsite $OBJ --ignore-not-found >/dev/null
  check "no VPCSite $OBJ is left" none_left
  if [ -f "$WORK/filters.before" ]; then check "the real gateway's filters are as before" unchanged; fi
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

# guard: refuse a range outside the test range and any VPCSite this script did not make
# (a real site's object would be overwritten).
guard() {
  case "$NET" in
    10.254.*) ;;
    *) echo "NET $NET is outside the test range 10.254.0.0/16"; exit 2 ;;
  esac
  local other
  other=$(k get vpcsite -o name 2>/dev/null | grep -v "/$OBJ\$")
  [ -z "$other" ] || { echo "$CTX has a VPCSite this script did not make: $other"; exit 2; }
}

case "${1:-}" in up|check|down|all) guard ;; esac
case "${1:-}" in
  up) up ;;
  check) verify ;;
  down) down ;;
  all) trap down EXIT; up && verify ;;
  *) echo "usage: $0 up|check|down|all"; exit 2 ;;
esac
