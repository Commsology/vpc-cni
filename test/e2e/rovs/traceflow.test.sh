#!/bin/bash
# Self-test for traceflow.sh that needs no cluster: the file is executable,
# parses, refuses a cluster where its namespace exists but is not its own, and
# `all` still runs down when up fails.
#
#   test/e2e/rovs/traceflow.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
PASSED=0; FAILED=0
ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi; }

expect "traceflow.sh is executable" test -x "$HERE/traceflow.sh"
expect "traceflow.sh parses"        bash -n "$HERE/traceflow.sh"

# run <namespace owner label> <step>: run the script against a stubbed oc,
# ibmcloud and curl; namespace tf-e2e exists with that owner label value
# ("" = no namespace). The oc calls are left in $d/calls.
run() {
  d=$(mktemp -d); mkdir "$d/bin"
  printf '#!/bin/sh\necho "oc $*" >> "%s/calls"\ncase "$*" in *"get ns tf-e2e"*) [ -n "%s" ] && echo "%s" && exit 0; exit 1;; esac\nexit 0\n' "$d" "$1" "$1" > "$d/bin/oc"
  printf '#!/bin/sh\necho "[]"\n' > "$d/bin/ibmcloud"
  printf '#!/bin/sh\nexit 7\n' > "$d/bin/curl"
  chmod +x "$d/bin/oc" "$d/bin/ibmcloud" "$d/bin/curl"
  printf 'export CTX=ctx-prod VPC_ID=v-prod PGW_ID=pgw RG_ID=rg ZONE=eu-de-3\n' > "$d/prod.env"
  PATH="$d/bin:$PATH" WORK="$d/work" PROD_ENV="$d/prod.env" LIMIT=1 bash "$HERE/traceflow.sh" "$2" > "$d/out" 2>&1
}
changed() { grep -Eq "oc .*(apply|delete|create)" "$d/calls" 2>/dev/null; }
refuses() { run "$1" "$2"; local rc=1; grep -q "$3" "$d/out" && ! changed && rc=0; rm -r "$d"; return $rc; }
cleans_up() { run "" all; local rc=1; grep -q "delete ns tf-e2e" "$d/calls" && rc=0; rm -r "$d"; return $rc; }

for step in up check down all; do
  expect "$step refuses a tf-e2e namespace it did not make" refuses "someone-else" "$step" "did not make"
done
expect "all runs down when up fails" cleans_up

echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
