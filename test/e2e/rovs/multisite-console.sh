#!/bin/bash
# Scenario T14h: the BFF and the console change a site. One cluster (the DR
# site), one VPCSite named ms-console-e2e (spec name dr, no link) (spec
# 2026-10-19-multi-site-prod-dr-design.md, plan 2026-10-27-multi-site-4).
#
#   DR_ENV=<file> test/e2e/rovs/multisite-console.sh [up|check|down|all]
#
# The env file exports CTX and, if needed, KUBECONFIG. The cluster's operator
# must run with site.name dr. Nothing here is billed.
#
# up:    the VPCSite, Standby, epoch 1; wait until it is Ready.
# check: through the BFF: the site is listed; a console admin (read-only on
#        vpcsites) gets 403; the site owner gets 400 for a wrong name and 200
#        for the right one; the epoch rises by one; the site converges Active
#        and site_state reads 1; stand down converges Standby with a
#        SiteDeactivated event.
# down:  delete the VPCSite, the service accounts, the bindings and the
#        temporary ClusterRole.
# all:   up, check and down; down runs even when a step fails midway.
set -uo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
. "$HERE/lib.sh"

: "${DR_ENV:?file with the dr site settings}"
. "$DR_ENV"
: "${CTX:?}"
APP=${APP_NS:-rovs-vpc-cni-lite}
PORT=${PORT:-18447}
METRICS_PORT=${METRICS_PORT:-18448}
# OBJ is the VPCSite this script makes. It never touches another one.
OBJ=ms-console-e2e
ADMIN_SA=ms-console-admin
OWNER_SA=ms-console-owner
METRICS_SA=ms-console-metrics
EDITOR_ROLE=ms-console-e2e-site-editor
LIMIT=${LIMIT:-300}
WORK=${WORK:-${XDG_STATE_HOME:-$HOME/.local/state}/rovs-e2e/multisite-console}
mkdir -p "$WORK" && chmod 700 "$WORK"

field() { k get vpcsite $OBJ -o jsonpath="$1" 2>/dev/null; }
settled() { [ "$(field '{.status.state}/{.status.phase}/{.status.epoch}')" = "$1/Ready/$(field '{.spec.epoch}')" ]; }

up() {
  k apply -f - >/dev/null <<EOF
apiVersion: vpc.rovs.ibm.com/v1alpha1
kind: VPCSite
metadata: {name: $OBJ}
spec: {name: dr, state: Standby, epoch: 1}
EOF
  wait_for "$LIMIT" settled Standby || { echo "the site never settled: $(field '{.status.phase} {.status.readiness}')"; exit 1; }
  echo "site $OBJ Standby at epoch $(field '{.spec.epoch}')"
}

# post <token file> <action> <typed name>: the HTTP code of a site change.
post() {
  curl -sk -o "$WORK/last.json" -w '%{http_code}' --max-time 30 -X POST -H "@$1" -H 'Content-Type: application/json' \
    -d "{\"confirm\":\"$3\"}" "https://localhost:$PORT/api/v1/sites/$OBJ/$2"
}
code_is() { [ "$1" = "$2" ]; }
listed() { curl -sk --max-time 30 -H "@$1" "https://localhost:$PORT/api/v1/sites" | jq -e --arg n "$OBJ" '[.[] | select(.metadata.name == $n)] | length == 1' >/dev/null; }
epoch_is() { [ "$(field '{.spec.epoch}')" = "$1" ]; }
# site_state_is <value>: some operator pod reports site_state{site="dr"} at that
# value. The API server cannot proxy to pods here, so each pod is port-forwarded.
site_state_is() {
  local pod pf found=1
  for pod in $(k -n "$APP" get pods -l app.kubernetes.io/component=operator -o name 2>/dev/null); do
    # oc itself, not the k function: $! must be the process that holds the port.
    oc --context "$CTX" -n "$APP" port-forward "$pod" "$METRICS_PORT:8080" >/dev/null 2>&1 &
    pf=$!
    sleep 3
    # Read the whole page first: grep -q stops early, and with pipefail the
    # cut-off curl would fail the match.
    curl -sk --max-time 10 -H "@$WORK/metrics-hdr" "https://localhost:$METRICS_PORT/metrics" > "$WORK/metrics"
    grep -qx "site_state{site=\"dr\"} $1" "$WORK/metrics" && found=0
    kill $pf 2>/dev/null; wait $pf 2>/dev/null
    [ $found = 0 ] && return 0
  done
  return 1
}
deactivated_event() { k get events -A --field-selector "involvedObject.name=$OBJ,reason=SiteDeactivated" -o name 2>/dev/null | grep -q .; }

verify() {
  [ -n "$(field '{.metadata.name}')" ] || { echo "run up first"; exit 2; }
  oc --context "$CTX" -n "$APP" port-forward svc/rovs-vpc-cni-lite-bff "$PORT:8443" >/dev/null 2>&1 &
  local pf=$!
  local hdr; hdr=$(mktemp -d); chmod 700 "$hdr"
  trap 'kill $pf 2>/dev/null; rm -rf "$hdr"' RETURN
  k -n "$APP" create sa $ADMIN_SA >/dev/null 2>&1
  k -n "$APP" create sa $OWNER_SA >/dev/null 2>&1
  k -n "$APP" create sa $METRICS_SA >/dev/null 2>&1
  k create clusterrolebinding $METRICS_SA --clusterrole=rovs-vpc-cni-lite-metrics-reader --serviceaccount="$APP:$METRICS_SA" >/dev/null 2>&1
  ( umask 077; printf 'Authorization: Bearer %s\n' "$(k -n "$APP" create token $METRICS_SA --duration=30m)" > "$WORK/metrics-hdr" )
  k create clusterrolebinding $ADMIN_SA --clusterrole=rovs-vpc-cni-lite-admin --serviceaccount="$APP:$ADMIN_SA" >/dev/null 2>&1
  k create clusterrolebinding $OWNER_SA --clusterrole=rovs-vpc-cni-lite-admin --serviceaccount="$APP:$OWNER_SA" >/dev/null 2>&1
  k create clusterrole $EDITOR_ROLE --verb=update --resource=vpcsites.vpc.rovs.ibm.com --resource-name=$OBJ >/dev/null 2>&1
  k create clusterrolebinding $EDITOR_ROLE --clusterrole=$EDITOR_ROLE --serviceaccount="$APP:$OWNER_SA" >/dev/null 2>&1
  ( umask 077
    printf 'Authorization: Bearer %s\n' "$(k -n "$APP" create token $ADMIN_SA --duration=30m)" > "$hdr/admin"
    printf 'Authorization: Bearer %s\n' "$(k -n "$APP" create token $OWNER_SA --duration=30m)" > "$hdr/owner" )
  sleep 5
  local e0; e0=$(field '{.spec.epoch}')

  check "the BFF lists the site" wait_for 60 listed "$hdr/admin"
  check "a console admin cannot activate (403)" code_is "$(post "$hdr/admin" activate dr)" 403
  check "a wrong name is refused (400)" code_is "$(post "$hdr/owner" activate DR)" 400
  check "the epoch did not move" epoch_is "$e0"
  check "the site owner activates (200)" code_is "$(post "$hdr/owner" activate dr)" 200
  check "the epoch rose by one" epoch_is $((e0 + 1))
  check "the site converges Active" wait_for "$LIMIT" settled Active
  check "site_state reads 1" wait_for 60 site_state_is 1
  check "activating an Active site is refused (409)" code_is "$(post "$hdr/owner" activate dr)" 409
  check "the site owner stands it down (200)" code_is "$(post "$hdr/owner" deactivate dr)" 200
  check "the site converges Standby" wait_for "$LIMIT" settled Standby
  check "a SiteDeactivated event" wait_for 60 deactivated_event
  check "site_state reads 0" wait_for 60 site_state_is 0
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

down() {
  k delete vpcsite $OBJ --ignore-not-found >/dev/null
  k delete clusterrolebinding $ADMIN_SA $OWNER_SA $METRICS_SA $EDITOR_ROLE --ignore-not-found >/dev/null
  k delete clusterrole $EDITOR_ROLE --ignore-not-found >/dev/null
  k -n "$APP" delete sa $ADMIN_SA $OWNER_SA $METRICS_SA --ignore-not-found >/dev/null
  check "the VPCSite is gone" sh -c "! oc --context '$CTX' get vpcsite $OBJ >/dev/null 2>&1"
  echo "passed $PASSED, failed $FAILED"
  [ "$FAILED" = 0 ]
}

# guard: refuse any VPCSite this script did not make (a real site's object
# would be changed), and any gateway (the test site would hold it back).
guard() {
  local other
  other=$(k get vpcsite -o name 2>/dev/null | grep -v "/$OBJ\$")
  [ -z "$other" ] || { echo "$CTX has a VPCSite this script did not make: $other"; exit 2; }
  other=$(k get vng -A -o jsonpath='{range .items[*]}{.metadata.namespace}/{.metadata.name}{"\n"}{end}' 2>/dev/null)
  [ -z "$other" ] || { echo "$CTX has gateways; the test site would hold them back: $other"; exit 2; }
}

case "${1:-}" in up|check|down|all) guard ;; esac
case "${1:-}" in
  up) up ;;
  check) verify ;;
  down) down ;;
  all) trap down EXIT; up && verify ;;
  *) echo "usage: $0 up|check|down|all"; exit 2 ;;
esac
