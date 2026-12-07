#!/bin/bash
# Self-test for release-check.sh. Uses stub suite scripts, so it needs no cluster.
#
#   test/e2e/rovs/release-check.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
PASSED=0
FAILED=0

ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { # <name> <command...>
  local name=$1; shift
  if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi
}

# fresh: a stub suite directory. Each stub appends "<script> <args>" to calls.log
# and then fails, hangs or passes as the STUB_FAIL and STUB_HANG lists say.
fresh() {
  T=$(mktemp -d)
  mkdir "$T/suite"
  for s in precheck.sh run.sh security.sh ha.sh onetoone.sh vpn.sh tenants.sh firewall-gate.sh lb-gate.sh flowlog-gate.sh traceflow.sh flows.sh gwroute.sh vpn-gateway.sh multisite-dns.sh multisite-console.sh multisite-onedef.sh multisite-full.sh multisite-negative.sh; do
    cat > "$T/suite/$s" <<'EOF'
#!/bin/bash
name=$(basename "$0")
echo "$name${*:+ $*}" >> "$STUB_CALLS"
echo "$name${1:+ $1} NET=${NET:-unset} T12_CIDR=${T12_CIDR:-unset}" >> "$STUB_CALLS.env"
[ -n "${PROD_ENV:-}" ] && [ -f "$PROD_ENV" ] && echo "$name ENVFILE $(tr '\n' ' ' < "$PROD_ENV")" >> "$STUB_CALLS.env"
[ -n "${DR_ENV:-}" ] && echo "$name DR_ENV=$DR_ENV" >> "$STUB_CALLS.env"
key="$name${1:+ $1}"
case ",$STUB_HANG," in *",$key,"*) sleep 30 ;; esac
case ",$STUB_REFUSE," in *",$key,"*) echo "stub $name refused to start"; exit 2 ;; esac
case ",$STUB_FAIL," in *",$key,"*) echo "stub $name failed"; exit 1 ;; esac
echo "stub $name ok"
EOF
    chmod +x "$T/suite/$s"
  done
  export STUB_CALLS="$T/calls.log" STUB_FAIL="" STUB_HANG="" STUB_REFUSE=""
  : > "$STUB_CALLS"
  export SUITE_DIR="$T/suite" LOG_DIR="$T/logs" LEAK_CMD="true"
  export CTX=c CLUSTER_ID=x VPC_ID=v RG_ID=r PGW_ID=p
  unset COS_INSTANCE_ID SKIP STEP_TIMEOUT ZONE DR_ENV PROD_ENV
}

run() { OUT=$("$HERE/release-check.sh" "$@" 2>&1); RC=$?; }
called() { grep -qx -- "$1" "$STUB_CALLS"; }
order() { # <a> <b>: line of a comes before line of b
  local a b
  a=$(grep -nx -- "$1" "$STUB_CALLS" | head -1 | cut -d: -f1)
  b=$(grep -nx -- "$2" "$STUB_CALLS" | head -1 | cut -d: -f1)
  [ -n "$a" ] && [ -n "$b" ] && [ "$a" -lt "$b" ]
}

if [ ! -x "$HERE/release-check.sh" ]; then
  no "release-check.sh exists and is executable"
  echo "== every script the release check starts is executable"
for s in $(grep -oE '^ *(NET=[^ ]+ )?step [a-z0-9-]+ (yes|no) [a-z0-9-]+\.sh' "$HERE/release-check.sh" | awk '{print $NF}' | sort -u); do
  expect "$s is executable"                    [ -x "$HERE/$s" ]
done

echo "== result: $PASSED passed, $FAILED failed"; exit 1
fi

echo "== everything passes"
fresh; run
expect "exit 0"                                [ "$RC" = 0 ]
expect "prints RESULT: PASS"                   sh -c "echo '$OUT' | grep -q 'RESULT: PASS'"
expect "precheck runs before the first up"     order "precheck.sh" "run.sh up"
expect "run.sh runs up, check, down in order"  sh -c "grep -nx 'run.sh up' '$STUB_CALLS' >/dev/null && grep -nx 'run.sh check' '$STUB_CALLS' >/dev/null && grep -nx 'run.sh down' '$STUB_CALLS' >/dev/null"
expect "check runs before security"            order "run.sh check" "security.sh"
expect "security runs before down"             order "security.sh" "run.sh down"
expect "ha runs with all"                      called "ha.sh all"
expect "onetoone runs with all"                 called "onetoone.sh all"
expect "onetoone runs after ha and before tenants" sh -c "grep -nx 'ha.sh all' '$STUB_CALLS' >/dev/null && grep -nx 'onetoone.sh all' '$STUB_CALLS' >/dev/null && grep -nx 'tenants.sh all' '$STUB_CALLS' >/dev/null"
expect "ha runs after down and before tenants" sh -c "grep -nx 'run.sh down' '$STUB_CALLS' >/dev/null && grep -nx 'ha.sh all' '$STUB_CALLS' >/dev/null"
expect "vpn runs with all"                     called "vpn.sh all"
expect "vpn runs after onetoone and before tenants" order "onetoone.sh all" "vpn.sh all"
expect "tenants runs after vpn"                order "vpn.sh all" "tenants.sh all"
expect "tenants runs with all"                 called "tenants.sh all"
expect "firewall gate runs with all"           called "firewall-gate.sh all"
expect "lb gate runs with all"                 called "lb-gate.sh all"
expect "flow log gate is skipped without COS"  sh -c "! grep -q flowlog '$STUB_CALLS'"
expect "table names every step"                sh -c "echo '$OUT' | grep -q 'security' && echo '$OUT' | grep -q 'tenants'"
expect "a log file exists per step"            sh -c "ls '$LOG_DIR' | grep -q security"

echo "== later scenarios (T19 to T22) and multi-site"
fresh; export ZONE=eu-de-3; run
expect "exit 0"                                [ "$RC" = 0 ]
expect "traceflow runs with all"               called "traceflow.sh all"
expect "flows runs with all"                   called "flows.sh all"
expect "gwroute runs with all"                 called "gwroute.sh all"
expect "vpn-gateway runs with all"             called "vpn-gateway.sh all"
expect "later scenarios run after the lb gate" order "lb-gate.sh all" "traceflow.sh all"
expect "the table names flows and vpn-gateway" sh -c "echo '$OUT' | grep -q 'flows' && echo '$OUT' | grep -q 'vpn-gateway'"
expect "the scenarios get an env file with the settings" grep -q 'flows.sh ENVFILE .*CTX=c .*VPC_ID=v .*PGW_ID=p .*RG_ID=r .*ZONE=eu-de-3' "$STUB_CALLS.env"
expect "multi-site steps do not run without DR_ENV" sh -c "! grep -q multisite '$STUB_CALLS'"
fresh; run
expect "without ZONE the later scenarios are skipped, the run still passes" sh -c "[ '$RC' = 0 ] && ! grep -q 'flows.sh' '$STUB_CALLS' && echo '$OUT' | grep -q 'ZONE'"
fresh; export ZONE=eu-de-3 DR_ENV=/tmp/dr.env; run
expect "multisite-dns runs with all when DR_ENV is set"     called "multisite-dns.sh all"
expect "multisite-console runs with all when DR_ENV is set" called "multisite-console.sh all"
expect "the DR env file reaches the multi-site steps"       grep -q 'multisite-dns.sh DR_ENV=/tmp/dr.env' "$STUB_CALLS.env"
expect "multisite-onedef runs with all when DR_ENV is set"  called "multisite-onedef.sh all"
expect "multisite-full runs with all when DR_ENV is set"    called "multisite-full.sh all"
expect "multisite-negative is skipped without UNTAGGED_TGW" sh -c "! grep -q multisite-negative '$STUB_CALLS' && echo '$OUT' | grep -q UNTAGGED_TGW"
fresh; export ZONE=eu-de-3 DR_ENV=/tmp/dr.env UNTAGGED_TGW=tgw-other; run
expect "multisite-negative runs with all when UNTAGGED_TGW is set" called "multisite-negative.sh all"
fresh; export ZONE=eu-de-3 STUB_FAIL="flows.sh all"; run
expect "a failed later scenario fails the run and the rest still run" sh -c "[ '$RC' = 1 ] && grep -qx 'vpn-gateway.sh all' '$STUB_CALLS'"
fresh; export ZONE=eu-de-3 SKIP="traceflow flows gwroute vpn-gateway"; run
expect "later scenarios can be left out with SKIP" sh -c "[ '$RC' = 0 ] && ! grep -q 'traceflow.sh\\|flows.sh\\|gwroute.sh\\|vpn-gateway.sh' '$STUB_CALLS'"

echo "== address blocks on the shared cluster"
# 10.250.2.0/24 belongs to another team's subnet, so the defaults that sit in it must move.
fresh; run
expect "up gets the T12 block outside 10.250.2.0/24"  grep -q 'run.sh up .*T12_CIDR=10.250.3.192/26' "$STUB_CALLS.env"
expect "the firewall gate uses 10.250.3"        grep -q 'firewall-gate.sh all NET=10.250.3 ' "$STUB_CALLS.env"
expect "run.sh keeps its own NET"               grep -q 'run.sh up NET=unset' "$STUB_CALLS.env"
fresh; export T12_CIDR=10.250.1.64/26 FW_NET=10.250.1; run
expect "T12_CIDR from the caller wins"          grep -q 'run.sh up .*T12_CIDR=10.250.1.64/26' "$STUB_CALLS.env"
expect "FW_NET from the caller wins"            grep -q 'firewall-gate.sh all NET=10.250.1 ' "$STUB_CALLS.env"
unset T12_CIDR FW_NET

echo "== a step fails: later steps still run, down still runs"
fresh; export STUB_FAIL="security.sh"; run
expect "exit 1"                                [ "$RC" = 1 ]
expect "prints RESULT: FAIL"                   sh -c "echo '$OUT' | grep -q 'RESULT: FAIL'"
expect "down still runs"                       called "run.sh down"
expect "tenants still runs"                    called "tenants.sh all"

echo "== ha fails: the run fails, later steps still run"
fresh; export STUB_FAIL="ha.sh all"; run
expect "exit 1"                                [ "$RC" = 1 ]
expect "prints RESULT: FAIL"                   sh -c "echo '$OUT' | grep -q 'RESULT: FAIL'"
expect "tenants still runs"                    called "tenants.sh all"
expect "ha ran after down"                     order "run.sh down" "ha.sh all"
expect "tenants ran after ha"                  order "ha.sh all" "tenants.sh all"

echo "== a check run fails: down still runs"
fresh; export STUB_FAIL="run.sh check"; run
expect "exit 1"                                [ "$RC" = 1 ]
expect "down still runs"                       called "run.sh down"
expect "security still runs (up worked)"       called "security.sh"

echo "== up fails: check and security are skipped, down still runs"
fresh; export STUB_FAIL="run.sh up"; run
expect "exit 1"                                [ "$RC" = 1 ]
expect "check did not run"                     sh -c "! grep -qx 'run.sh check' '$STUB_CALLS'"
expect "security did not run"                  sh -c "! grep -qx 'security.sh' '$STUB_CALLS'"
expect "down ran"                              called "run.sh down"
expect "table shows SKIP"                      sh -c "echo '$OUT' | grep -q SKIP"

echo "== up refuses to start (exit 2): nothing was created, so down is skipped"
fresh; export STUB_REFUSE="run.sh up"; run
expect "exit 1"                                [ "$RC" = 1 ]
expect "down did not run"                      sh -c "! grep -qx 'run.sh down' '$STUB_CALLS'"
expect "check did not run"                     sh -c "! grep -qx 'run.sh check' '$STUB_CALLS'"
expect "tenants still ran"                     called "tenants.sh all"

echo "== precheck fails: nothing else runs"
fresh; export STUB_FAIL="precheck.sh"; run
expect "exit 1"                                [ "$RC" = 1 ]
expect "only precheck was called"              sh -c "[ \"\$(wc -l < '$STUB_CALLS' | tr -d ' ')\" = 1 ]"

echo "== missing variable"
fresh; unset PGW_ID; run
expect "exit 2"                                [ "$RC" = 2 ]
expect "nothing was called"                    sh -c "[ ! -s '$STUB_CALLS' ]"

echo "== leftovers after a step fail that step"
fresh; export LEAK_CMD="echo nrt-e2e-leftover"; run
expect "exit 1"                                [ "$RC" = 1 ]
expect "output names the leftover"             sh -c "echo '$OUT' | grep -q nrt-e2e-leftover"

echo "== flow log gate with COS_INSTANCE_ID"
fresh; export COS_INSTANCE_ID=abc; run
expect "flow log gate runs"                    called "flowlog-gate.sh all"

echo "== SKIP list"
fresh; export SKIP="lb-gate firewall-gate ha"; run
expect "exit 0"                                [ "$RC" = 0 ]
expect "lb gate did not run"                   sh -c "! grep -q lb-gate '$STUB_CALLS'"
expect "firewall gate did not run"             sh -c "! grep -q firewall-gate '$STUB_CALLS'"
expect "ha did not run"                        sh -c "! grep -q 'ha.sh' '$STUB_CALLS'"
expect "tenants still ran"                     called "tenants.sh all"

echo "== a hanging step is killed"
fresh; export STUB_HANG="tenants.sh all" STEP_TIMEOUT=2; run
expect "exit 1"                                [ "$RC" = 1 ]
expect "output says timed out"                 sh -c "echo '$OUT' | grep -qi 'timed out'"
expect "later steps still ran"                 called "lb-gate.sh all"

echo "== every script the release check starts is executable"
for s in $(grep -oE '^ *(NET=[^ ]+ )?step [a-z0-9-]+ (yes|no) [a-z0-9-]+\.sh' "$HERE/release-check.sh" | awk '{print $NF}' | sort -u); do
  expect "$s is executable"                    [ -x "$HERE/$s" ]
done

echo "== the load balancer's /28 can be placed anywhere (10.250.1.0/24 now belongs to another team)"
expect "lb-gate.sh reads LB_CIDR"             grep -q 'LB_CIDR=${LB_CIDR:-' "$HERE/lb-gate.sh"
expect "lb.sh reads LB_CIDR"                  grep -q 'LB_CIDR=${LB_CIDR:-' "$HERE/lb.sh"
expect "lb-gate.sh builds its subnet from LB_CIDR" grep -q -- '--ipv4-cidr-block "$LB_CIDR"' "$HERE/lb-gate.sh"
expect "lb.sh builds its subnet from LB_CIDR"      grep -q -- '--ipv4-cidr-block "$LB_CIDR"' "$HERE/lb.sh"
expect "the release check defaults LB_CIDR inside 10.250.3.0/24" grep -q 'LB_CIDR:=10.250.3.192/28' "$HERE/release-check.sh"

echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
