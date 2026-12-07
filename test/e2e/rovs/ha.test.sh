#!/bin/bash
# Self-test for the measuring tool and the syntax of ha.sh. Needs no cluster.
#
#   test/e2e/rovs/ha.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
TOOL="$HERE/ha-tool.py"
T=$(mktemp -d); trap 'rm -rf "$T"; [ -z "${SRV:-}" ] || kill "$SRV" 2>/dev/null' EXIT
PASSED=0; FAILED=0
ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi; }
# series <from> <to> <step>: one success time per line
series() { python3 -c "
import sys
a,b,s=map(float,sys.argv[1:4]); t=a
while t<=b+1e-9:
    print('%.3f' % t); t+=s" "$@"; }

echo "== gaps"
{ series 90 100 0.2; series 107.4 120 0.2; } > "$T/hole"
expect "a hole from 100.0 to 107.4 measures 7.4 s"  sh -c "[ \"\$(python3 '$TOOL' gaps '$T/hole' 95 115)\" = 7.4 ]"
series 90 120 0.2 > "$T/steady"
expect "an unbroken series measures under 0.5 s"    sh -c "python3 '$TOOL' gaps '$T/steady' 95 115 | awk '{exit !(\$1 < 0.5)}'"
series 90 100 0.2 > "$T/dead"
expect "no success after the cut is the whole window and exit 1"  sh -c "[ \"\$(python3 '$TOOL' gaps '$T/dead' 100 130 || true)\" = 30.0 ] && ! python3 '$TOOL' gaps '$T/dead' 100 130 >/dev/null"
expect "lines marked fail are not successes"        sh -c "printf '100.0 ok\n101.0 fail\n102.0 fail\n103.0 ok\n' > '$T/mixed' && [ \"\$(python3 '$TOOL' gaps '$T/mixed' 100 103)\" = 3.0 ]"

echo "== probe"
python3 -m http.server 18991 --bind 127.0.0.1 --directory "$T" >/dev/null 2>&1 & SRV=$!
sleep 1
python3 "$TOOL" probe http://127.0.0.1:18991/ "$T/probe" 0.2 3 >/dev/null 2>&1
expect "probe writes about 15 lines in 3 s"         sh -c "[ \$(wc -l < '$T/probe') -ge 10 ]"
expect "every line is an epoch and ok"              sh -c "! grep -v -E '^[0-9]+\\.[0-9]+ ok\$' '$T/probe'"
python3 "$TOOL" probe http://127.0.0.1:1/ "$T/refused" 0.2 1 >/dev/null 2>&1
expect "a refused connection is logged as fail"     sh -c "grep -q ' fail\$' '$T/refused'"

echo "== client VM cloud-init size"
# KubeVirt's admission webhook refuses cloud-init data over 2048 bytes; the first live run failed on it.
userdata_size() {
  E2E_PUBKEY="ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx t11" bash -c '
    . "$1/lib.sh"; eval "$(sed -n "/^guest_script()/,/^gateway_yaml()/p" "$1/ha.sh" | sed "\$d")"
    vm c ns "    - {name: l2net, cudnRef: l2}" "10.97.0.1" "" "$(client_extra)" no' _ "$HERE" | python3 -c '
import sys,re
t=sys.stdin.read()
body=re.search(r"userData: \|\n(.*?)\n\s+volumes|userData: \|\n(.*)",t,re.S)
lines=(body.group(1) or body.group(2)).split("\n"); ind=len(lines[0])-len(lines[0].lstrip())
print(sum(len(l[ind:])+1 for l in lines))'
}
size_ok() { [ "$(userdata_size)" -lt 1900 ]; }
expect "the client's cloud-init data is under 2048 bytes (max 1900)" size_ok

echo "== reading a long guest log"
# grep -q stops at the first match; with pipefail the producer's SIGPIPE then fails the check
# once the log is long (runs 5 and 6 on the live cluster).
set -o pipefail
saw_fn() { eval "$(sed -n '/^saw()/,/^}/p' "$HERE/ha.sh")"; }
saw_fn
NS=ns; CLIENT=c
probe_since() { python3 -c "
import sys
for i in range(200000): print('E2E 10:00:00 pingrx %d' % i)"; }
expect "a pattern in a 200000 line log is found under pipefail" saw ' pingrx '
not_saw() { ! saw ' nothing '; }
expect "a pattern that is not there is not found"                not_saw
set +o pipefail

echo "== flow state"
# The serial console ends every line with a carriage return; the first live run broke on it.
flow_fn() { eval "$(sed -n '/^flow_state()/,/^}/p' "$HERE/ha.sh")"; }
flow_fn
NS=ns; CLIENT=c
lines_survived() { printf 'E2E 10:00:01 flow bytes 1000000\r\nE2E 10:00:02 flow bytes 1100000\r\nE2E 10:01:30 flow bytes 9000000\r\n'; }
lines_reset() { printf 'E2E 10:00:01 flow bytes 1000000\r\nE2E 10:00:09 flow end 56\r\n'; }
probe_since() { "$LINES"; }
LINES=lines_survived; expect "a flow that kept growing survived (lines end in CR)" sh -c "[ \"$(flow_state 10:00:00)\" = survived ]"
LINES=lines_reset;    expect "a flow with an end line was reset"                    sh -c "[ \"$(flow_state 10:00:00)\" = reset ]"

echo "== ha.sh"
expect "ha.sh passes bash -n"                       bash -n "$HERE/ha.sh"
expect "ha.sh is executable"                        test -x "$HERE/ha.sh"
expect "ha.sh refuses an unknown verb"              sh -c "[ \"\$(CTX=x CLUSTER_ID=x VPC_ID=x RG_ID=x PGW_ID=x '$HERE/ha.sh' nonsense >/dev/null 2>&1; echo \$?)\" = 2 ]"

echo "== how the pair recovered after the active pod was killed"
# A killed active pod can be replaced before the operator records a failover; that is a valid recovery.
recovery_fn() { eval "$(sed -n '/^recovery_kind()/,/^}/p' "$HERE/ha.sh")"; }
recovery_fn
expect "the other member active is a failover"        sh -c "$(declare -f recovery_kind); [ \"\$(recovery_kind 0 1 u1 u1)\" = failover ]"
expect "the same member, new pod, is a restart"       sh -c "$(declare -f recovery_kind); [ \"\$(recovery_kind 0 0 u1 u2)\" = restart ]"
expect "the same member, same pod, is no recovery"    sh -c "$(declare -f recovery_kind); ! recovery_kind 0 0 u1 u1 >/dev/null"
expect "no active member and the same pod is no recovery" sh -c "$(declare -f recovery_kind); ! recovery_kind 0 '' u1 u1 >/dev/null"
expect "no new pod yet is no recovery"                sh -c "$(declare -f recovery_kind); ! recovery_kind 1 1 u1 '' >/dev/null"

echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
