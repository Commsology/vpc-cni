#!/bin/bash
# Self-test for multisite-onedef.sh that needs no cluster: the file is executable, parses,
# refuses a range outside the test range and a cluster that already has its namespace, and
# `up` renders the definition for both sites so that sitecheck passes and the two renderings
# differ only in the three per-site annotations.
#
#   test/e2e/rovs/multisite-onedef.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
PASSED=0; FAILED=0
ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi; }

expect "multisite-onedef.sh is executable" test -x "$HERE/multisite-onedef.sh"
expect "multisite-onedef.sh parses"        bash -n "$HERE/multisite-onedef.sh"

# run <namespace exists: yes|no> <BASE> <step>: run against a stubbed oc and ibmcloud. The
# output is in $d/out, the oc calls in $d/calls and the rendered files in $d/work.
run() {
  d=$(mktemp -d); mkdir "$d/bin"
  printf '#!/bin/sh\necho "oc $*" >> "%s/calls"\ncase "$*" in *"get ns"*) [ "%s" = yes ] || exit 1;; esac\nexit 0\n' "$d" "$1" > "$d/bin/oc"
  cat > "$d/bin/ibmcloud" <<'STUB'
#!/bin/sh
case "$*" in
  "is vpc "*) echo '{"default_security_group":{"id":"sg-site"},"default_network_acl":{"id":"acl-site"}}' ;;
  *) echo '[]' ;;
esac
exit 0
STUB
  chmod +x "$d/bin/oc" "$d/bin/ibmcloud"
  printf 'export CTX=ctx-prod VPC_ID=v-prod RG_ID=r PGW_ID=pgw-prod ZONE=eu-de-3 TGW_ID=tgw TGW_CONN=c-prod\n' > "$d/prod.env"
  printf 'export CTX=ctx-dr VPC_ID=v-dr RG_ID=r PGW_ID=pgw-dr ZONE=eu-de-2 TGW_ID=tgw TGW_CONN=c-dr\n' > "$d/dr.env"
  PATH="$d/bin:$PATH" WORK="$d/work" BASE="$2" PROD_ENV="$d/prod.env" DR_ENV="$d/dr.env" \
    bash "$HERE/multisite-onedef.sh" "$3" > "$d/out" 2>&1
}
changed() { grep -Eq "oc .*(apply|delete|create)" "$d/calls" 2>/dev/null; }
refuses() { run "$1" "$2" "$3"; local rc=1; grep -q "$4" "$d/out" && ! changed && rc=0; rm -r "$d"; return $rc; }
renders() {
  run no 10.254.70 up; local rc=1
  grep -q "PASS  sitecheck passes on the prod and dr renderings" "$d/out" &&
    grep -q "PASS  the renderings differ only in the three site annotations" "$d/out" &&
    grep -q "pgw-prod" "$d/work/prod.yaml" && grep -q "pgw-dr" "$d/work/dr.yaml" &&
    ! grep -q "pgw-dr" "$d/work/prod.yaml" && rc=0
  rm -r "$d"; return $rc
}

for step in up check down all; do
  expect "$step refuses a range outside 10.254.0.0/16" refuses no 10.240.64 "$step" "test range"
done
expect "up refuses a cluster that already has the namespace" refuses yes 10.254.70 up "already has namespace"
expect "up renders both sites: sitecheck passes, only the site annotations differ" renders

echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
