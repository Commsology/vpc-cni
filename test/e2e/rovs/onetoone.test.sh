#!/bin/bash
# Self-test for onetoone.sh that needs no cluster: the file is executable, parses, and
# refuses an unknown verb before it touches anything.
#
#   test/e2e/rovs/onetoone.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
PASSED=0; FAILED=0
ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi; }

expect "onetoone.sh is executable"       test -x "$HERE/onetoone.sh"
expect "onetoone.sh parses"              bash -n "$HERE/onetoone.sh"
expect "onetoone.sh needs the cluster variables" sh -c "! env -u CTX bash '$HERE/onetoone.sh' up"

# A killed active pod may come back in place before the operator records a failover (issue #409);
# the pod-kill check must accept that, as ha.sh does.
rk() { sed -n '/^recovery_kind()/,/^}/p' "$HERE/onetoone.sh"; }
expect "onetoone.sh defines recovery_kind"            sh -c "[ -n \"\$(sed -n '/^recovery_kind()/,/^}/p' '$HERE/onetoone.sh')\" ]"
expect "the other member active is a failover"        sh -c "$(rk); [ \"\$(recovery_kind 0 1 u1 u1)\" = failover ]"
expect "the same member, new pod, is a restart"       sh -c "$(rk); [ \"\$(recovery_kind 0 0 u1 u2)\" = restart ]"
expect "the same member, same pod, is no recovery"    sh -c "$(rk); ! recovery_kind 0 0 u1 u1 >/dev/null"
expect "the pod-kill check accepts a restart"         grep -q 'T13 the pair recovers (the other member takes over, or the same member restarts)' "$HERE/onetoone.sh"
echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
