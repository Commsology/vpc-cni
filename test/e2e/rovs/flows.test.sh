#!/bin/bash
# Self-test for flows.sh that needs no cluster: the file is executable, parses,
# refuses a cluster where its namespace exists but is not its own, pins the
# context on every oc and helm call, switches the feature off before it
# removes the VMs, and `all` still runs down when up fails.
#
#   test/e2e/rovs/flows.test.sh
set -u
HERE=$(cd "$(dirname "$0")" && pwd)
PASSED=0; FAILED=0
ok() { echo "PASS  $1"; PASSED=$((PASSED + 1)); }
no() { echo "FAIL  $1"; FAILED=$((FAILED + 1)); }
expect() { local name=$1; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else no "$name"; fi; }

expect "flows.sh is executable" test -x "$HERE/flows.sh"
expect "flows.sh parses"        bash -n "$HERE/flows.sh"

DIGEST=$(printf 'a%.0s' $(seq 64))
GOOD='{"flowMonitoring":{"enabled":false,"internalRanges":["10.0.0.0/8"],"agent":{"image":"quay.io/x/agent@sha256:'$DIGEST'"}}}'

# run <namespace owner label> <step>: run the script against a stubbed oc,
# helm, ibmcloud, virtctl and curl; namespace tf-e2e exists with that owner
# label value ("" = no namespace). Every oc and helm call is left in
# $d/calls, in order; the output in $d/out.
run() {
  d=$(mktemp -d); mkdir "$d/bin"
  printf '#!/bin/sh\necho "oc $*" >> "%s/calls"\ncase "$*" in *"get ns tf-e2e"*) [ -n "%s" ] && echo "%s" && exit 0; exit 1;; esac\nexit 0\n' "$d" "$1" "$1" > "$d/bin/oc"
  printf '%s' "${HELM_VALUES:-$GOOD}" > "$d/values.json"
  # SWITCHED_ON=1: this run had switched flow monitoring on (the record down looks for).
  if [ -n "${SWITCHED_ON:-}" ]; then mkdir -p "$d/work"; : > "$d/work/flows-switched-on"; fi
  cat > "$d/bin/helm" <<EOF
#!/bin/sh
echo "helm \$*" >> "$d/calls"
case "\$*" in
  *"get values"*) cat "$d/values.json"; exit 0;;
  *enabled=false*) [ -n "${HELM_FAIL:-}" ] && exit 1;;
esac
exit 0
EOF
  printf '#!/bin/sh\necho "[]"\n' > "$d/bin/ibmcloud"
  printf '#!/bin/sh\nexit 7\n' > "$d/bin/curl"
  printf '#!/bin/sh\nexit 1\n' > "$d/bin/virtctl"
  chmod +x "$d/bin/oc" "$d/bin/helm" "$d/bin/ibmcloud" "$d/bin/curl" "$d/bin/virtctl"
  printf 'export CTX=ctx-prod VPC_ID=v-prod PGW_ID=pgw RG_ID=rg ZONE=eu-de-3\n' > "$d/prod.env"
  PATH="$d/bin:$PATH" WORK="$d/work" PROD_ENV="$d/prod.env" LIMIT=1 bash "$HERE/flows.sh" "$2" > "$d/out" 2>&1
}
changed() { grep -Eq "^oc .*(apply|delete|create)|^helm .*upgrade" "$d/calls" 2>/dev/null; }
refuses() { run "$1" "$2"; local rc=1; grep -q "$3" "$d/out" && ! changed && rc=0; rm -r "$d"; return $rc; }
cleans_up() { run "" all; local rc=1; grep -q "delete ns tf-e2e" "$d/calls" && rc=0; rm -r "$d"; return $rc; }
switches_off_first() {
  SWITCHED_ON=1 run "" down
  local off ns rc=1
  off=$(grep -n "^helm .*upgrade.*flowMonitoring.enabled=false" "$d/calls" | head -1 | cut -d: -f1)
  ns=$(grep -n "delete ns tf-e2e" "$d/calls" | head -1 | cut -d: -f1)
  [ -n "$off" ] && [ -n "$ns" ] && [ "$off" -lt "$ns" ] && rc=0
  rm -r "$d"; return $rc
}
pins_context() {
  run "" all
  local rc=0
  grep -q "^oc " "$d/calls" && grep -q "^helm " "$d/calls" || rc=1
  ! grep "^oc " "$d/calls" | grep -qv "^oc --context ctx-prod " || rc=1
  ! grep "^helm " "$d/calls" | grep -qv " --kube-context ctx-prod " || rc=1
  rm -r "$d"; return $rc
}
keeps_values() {
  SWITCHED_ON=1 run "" down
  local rc=1
  grep "^helm " "$d/calls" | grep upgrade | grep -q -- "--reuse-values" && rc=0
  rm -r "$d"; return $rc
}

pod_guard() {
  eval "$(sed -n '/^targets_pod()/p' "$HERE/flows.sh")"
  targets_pod "curl http://172.23.4.5:8080/" && targets_pod "iperf3 -c 10.128.2.9" &&
    ! targets_pod "curl http://10.250.3.11:8080/" && ! targets_pod "iperf3 -c 10.254.51.10"
}
expect "no pod-network hook is left in either script" sh -c "! grep -q 'POD_NET_IFACE\\|podnet\\|nic_ok' '$HERE/flows.sh' '$HERE/traceflow.sh'"
expect "the 100 MB file hook is still there, off unless SERVE_BIGFILE is set" sh -c "grep -q 'SERVE_BIGFILE' '$HERE/traceflow.sh' && grep -q 'SERVE_BIGFILE=1' '$HERE/flows.sh'"
expect "a measured command that names a pod-network address is caught" pod_guard

# on_guest_agent: `on` runs the command through the guest agent in the VM's
# launcher pod (virtctl ssh cannot reach a LocalNet-only VM on prod), prints the
# guest's output and returns its exit code.
on_guest_agent() {
  d=$(mktemp -d); mkdir "$d/bin"
  cat > "$d/bin/oc" <<STUB
#!/bin/sh
echo "oc \$*" >> "$d/calls"
case "\$*" in
  *"get pod"*) echo virt-launcher-tf-a-x;;
  *'"execute":"guest-exec-status"'*'"pid":3'*) echo '{"return":{"exited":true,"exitcode":3,"out-data":"aGVsbG8K"}}';;
  *'"execute":"guest-exec-status"'*) echo '{"return":{"exited":true,"exitcode":0}}';;
  *'test -f'*) echo '{"return":{"pid":2}}';;
  *'cat /var/tmp/e2e/o.'*) echo '{"return":{"pid":3}}';;
  *guest-exec*) echo '{"return":{"pid":1}}';;
esac
STUB
  chmod +x "$d/bin/oc"
  local rc=1 out
  out=$(PATH="$d/bin:$PATH" CTX=c NS=tf-e2e WORK="$d" bash -c '
    k() { oc --context "$CTX" "$@"; }
    js() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)"; }
    eval "$(sed -n "/^targets_pod()/p;/^launcher()/p;/^ga()/p;/^MAILBOX=/p;/^gx() {/,/^}/p;/^on() {/,/^}/p" "'"$HERE"'/flows.sh")"
    on tf-a "echo hello; exit 3"; echo "rc=$?"')
  printf '%s' "$out" | grep -q '^hello$' && printf '%s' "$out" | grep -q '^rc=3$' &&
    grep -q 'virsh qemu-agent-command tf-e2e_tf-a ' "$d/calls" &&
    grep -q 'input-data' "$d/calls" && rc=0
  rm -r "$d"; return $rc
}
expect "on runs a command in the guest through the agent and returns its exit code" on_guest_agent
# with_runner: traceflow.sh adds the guest runner and the iperf3/fio packages to
# every VM's cloud-init only when RUNNER is set; T19 is unchanged.
runner_hook() {
  local yaml='                runcmd:
                  - [mkdir, -p, /srv/www]' on off
  on=$(printf '%s\n' "$yaml" | RUNNER=1 bash -c 'eval "$(sed -n "/^runner_line()/,/^}/p;/^with_runner()/,/^}/p" "'"$HERE"'/traceflow.sh")"; with_runner')
  off=$(printf '%s\n' "$yaml" | bash -c 'eval "$(sed -n "/^runner_line()/,/^}/p;/^with_runner()/,/^}/p" "'"$HERE"'/traceflow.sh")"; with_runner')
  [ "$off" = "$yaml" ] &&
    printf '%s' "$on" | grep -q 'packages: \[iperf3, fio\]' &&
    printf '%s' "$on" | grep -q '/var/tmp/e2e/c\.\*' &&
    printf '%s' "$on" | grep -q 'mkdir, -p, /srv/www'
}
expect "the guest runner and packages are added only when RUNNER is set" runner_hook
# step5_gate <tcp on value> <p32 value or empty>: runs step5 with stubbed
# measurements and prints its output. tcp is 100 with the agent off.
step5_gate() {
  d=$(mktemp -d)
  bash -c '
    WORK="'$d'"; APP=a; FAILED=0; PASSED=0
    check() { local n=$1; shift; if "$@" >/dev/null 2>&1; then echo "PASS  $n"; else echo "FAIL  $n"; FAILED=$((FAILED+1)); fi; }
    note() { :; }; agent_on() { STATE=on; }; agent_off() { STATE=off; }; agent_ds() { :; }; sleep() { :; }
    k() { :; }
    measure() { case $1 in tcp) [ "$STATE" = on ] && echo '"$1"' || echo 100;; udp) echo 50;; p32) '"${2:+echo $2}${2:-:}"';; esac; }
    eval "$(sed -n "/^step5() {/,/^}/p" "'"$HERE"'/flows.sh")"
    step5' 2>&1
  rm -r "$d"
}
gate_out=$(step5_gate 99 "")
expect "step 5: a load that could not be measured is not reported as a drop" sh -c "! printf '%s' '$gate_out' | grep -q STOP && printf '%s' '$gate_out' | grep -q 'FAIL  (5) p32: measured at least 3 times' && printf '%s' '$gate_out' | grep -q 'PASS  (5) tcp'"
gate_out=$(step5_gate 80 "")
expect "step 5: a measured drop over 5 % prints STOP" sh -c "printf '%s' '$gate_out' | grep -q STOP"
# flows_switch retries a failed helm upgrade (a dropped API connection is not a failed switch).
switch_retries() {
  d=$(mktemp -d); mkdir "$d/bin"
  cat > "$d/bin/helm" <<STUB
#!/bin/sh
echo x >> "$d/calls"
[ "\$(wc -l < "$d/calls")" -ge ${1:-2} ] && exit 0
exit 1
STUB
  chmod +x "$d/bin/helm"
  local rc
  PATH="$d/bin:$PATH" CTX=c APP=a RELEASE=r CHART=ch FLOW_RETRY_PAUSE=0 bash -c '
    eval "$(sed -n "/^flows_switch()/,/^}/p" "'"$HERE"'/flows.sh")"
    flows_switch true' >/dev/null 2>&1
  rc=$?
  SW_CALLS=$(wc -l < "$d/calls" | tr -d ' ')
  rm -r "$d"; return $rc
}
switch_retries 2 && [ "$SW_CALLS" = 2 ] && ok "flows_switch: one failed helm upgrade is retried and then succeeds" || no "flows_switch: one failed helm upgrade is retried and then succeeds"
switch_retries 99; [ "$?" != 0 ] && [ "$SW_CALLS" = 3 ] && ok "flows_switch: gives up after three tries" || no "flows_switch: gives up after three tries"

# T22_EXTRA_SET adds --set arguments to every chart switch (for example authentication on).
switch_args() {
  d=$(mktemp -d); mkdir "$d/bin"
  printf '#!/bin/sh\necho "$*" >> "%s/calls"\nexit 0\n' "$d" > "$d/bin/helm"
  chmod +x "$d/bin/helm"
  PATH="$d/bin:$PATH" CTX=c APP=a RELEASE=r CHART=ch FLOW_RETRY_PAUSE=0 T22_EXTRA_SET="$1" bash -c '
    eval "$(sed -n "/^flows_switch()/,/^}/p" "'"$HERE"'/flows.sh")"
    flows_switch true' >/dev/null 2>&1
  SW_ARGS=$(cat "$d/calls"); rm -r "$d"
}
switch_args "--set flowMonitoring.auth.enabled=true"
case "$SW_ARGS" in *"--set flowMonitoring.enabled=true --set flowMonitoring.auth.enabled=true"*) ok "flows_switch: T22_EXTRA_SET reaches helm";; *) no "flows_switch: T22_EXTRA_SET reaches helm";; esac
switch_args ""
case "$SW_ARGS" in *auth*) no "flows_switch: unset T22_EXTRA_SET adds nothing";; *) ok "flows_switch: unset T22_EXTRA_SET adds nothing";; esac

# T22_ONLY limits the steps verify runs.
only_steps() {
  bash -c '
    eval "$(sed -n "/^want() {/,/^}/p" "'"$HERE"'/flows.sh")"
    T22_ONLY="step1 cycle"; want step1 && want cycle && ! want step5 && ! want step7
    T22_ONLY=""; want step5 && want step7'
}
expect "T22_ONLY picks the steps to run; unset runs all" only_steps
expect "verify runs its steps through want" sh -c "grep -q 'want \$s' '$HERE/flows.sh'"
# gx keeps polling when the guest agent does not answer one status call (a VM under 32 iperf3 streams is too busy to).
gx_survives_busy_agent() {
  d=$(mktemp -d); mkdir "$d/bin"
  cat > "$d/bin/oc" <<STUB
#!/bin/sh
case "\$*" in
  *guest-exec-status*)
    n=\$(cat "$d/n" 2>/dev/null || echo 0); echo \$((n + 1)) > "$d/n"
    [ "\$n" -lt 1 ] && exit 1
    echo '{"return":{"exited":true,"exitcode":0,"out-data":"b2sK"}}';;
  *guest-exec*) echo '{"return":{"pid":7}}';;
esac
STUB
  chmod +x "$d/bin/oc"
  local out
  out=$(PATH="$d/bin:$PATH" CTX=c NS=tf-e2e bash -c '
    k() { oc --context "$CTX" "$@"; }
    js() { python3 -c "import json,sys;d=json.load(sys.stdin);print($1)"; }
    sleep() { :; }
    eval "$(sed -n "/^ga()/p;/^gx() {/,/^}/p" "'"$HERE"'/flows.sh")"
    gx pod vm "echo ok"; echo "rc=$?"' 2>/dev/null)
  rm -r "$d"
  printf '%s' "$out" | grep -q '^ok$' && printf '%s' "$out" | grep -q '^rc=0$'
}
expect "gx polls on after one failed status call" gx_survives_busy_agent
expect "the pin check ignores per-container pins (crun), which change whenever any pod starts" sh -c "grep '^bpf_count()' '$HERE/flows.sh' | grep -q 'sys/fs/bpf/crun'"
# iperf_json summarizes iperf3's JSON inside the guest (32 streams give megabytes, which the guest agent
# does not carry reliably), so the host only receives one number.
iperf_json_summarizes_in_guest() {
  local out w; w=$(mktemp -d)
  out=$(WORK=$w bash -c '
    on() { echo "$2" > "$WORK/cmd"; echo 2000.0; }
    eval "$(sed -n "/^iperf_json() {/,/^}/p" "'"$HERE"'/flows.sh")"
    iperf_json "iperf3 x -J" "round(d[\"end\"][\"sum_received\"][\"bits_per_second\"]/1e6,1)"' 2>&1)
  grep -q "iperf3 x -J | python3 -c" "$w/cmd" && [ "$out" = 2000.0 ]
  local rc=$?; rm -r "$w"; return $rc
}
expect "iperf_json has the guest summarize the JSON and returns the number" iperf_json_summarizes_in_guest
expect "flows.sh does not call virtctl" sh -c "! grep -v '^ *#' '$HERE/flows.sh' | grep -q 'virtctl '"

# release_refuses <values json>: up says why and changes nothing.
release_refuses() {
  HELM_VALUES=$1 run "" up; local rc=1
  grep -q "refusing" "$d/out" && ! changed && rc=0
  rm -r "$d"; return $rc
}
expect "up refuses a release that already has flow monitoring on" release_refuses '{"flowMonitoring":{"enabled":true,"internalRanges":["10.0.0.0/8"],"agent":{"image":"q@sha256:'$DIGEST'"}}}'
expect "up refuses a release with no internal ranges" release_refuses '{"flowMonitoring":{"enabled":false,"internalRanges":[],"agent":{"image":"q@sha256:'$DIGEST'"}}}'
expect "up refuses an agent image that is not pinned by digest" release_refuses '{"flowMonitoring":{"enabled":false,"internalRanges":["10.0.0.0/8"],"agent":{"image":"q:v2"}}}'

# down fails when the helm switch-off fails.
down_fails_on_helm() { SWITCHED_ON=1 HELM_FAIL=1 run "" down; local rc=$?; rm -r "$d"; [ "$rc" != 0 ]; }
expect "down exits non-zero when the helm switch-off fails" down_fails_on_helm

# all exits non-zero when up and check pass but down finds a leftover.
all_fails_on_leftover() {
  d=$(mktemp -d); mkdir "$d/bin"
  printf '#!/bin/sh\nexit 0\n' > "$d/bin/oc"; cp "$d/bin/oc" "$d/bin/helm"; cp "$d/bin/oc" "$d/bin/ibmcloud"; cp "$d/bin/oc" "$d/bin/curl"; chmod +x "$d/bin/"*
  printf 'export CTX=ctx-prod VPC_ID=v-prod PGW_ID=pgw RG_ID=rg ZONE=eu-de-3\n' > "$d/prod.env"
  sed -e '/^case "\${1:-}" in up|check|down|all) guard/,$d' -e "s|^HERE=.*|HERE=\"$HERE\"|" "$HERE/flows.sh" > "$d/head.sh"
  sed -n '/^case "\${1:-}" in$/,$p' "$HERE/flows.sh" > "$d/tail.sh"
  mkdir -p "$d/work"; : > "$d/work/flows-switched-on"
  cat > "$d/run.sh" <<EOF
HERE="$HERE"
. "$d/head.sh"
up() { :; }
verify() { return 0; }
leftovers() { check "leftover found" false; }
traceflow_down() { :; }
set -- all
. "$d/tail.sh"
EOF
  PATH="$d/bin:$PATH" WORK="$d/work" PROD_ENV="$d/prod.env" bash "$d/run.sh" > "$d/out" 2>&1
  local rc=$?; rm -r "$d"; [ "$rc" != 0 ]
}
expect "all exits non-zero when check passes but down finds a leftover" all_fails_on_leftover
expect "the UDP run is capped and fio waits for T22_STORAGE_WINDOW_AGREED" sh -c "grep -q -- '-u -l 128 -b 2G' '$HERE/flows.sh' && grep -q 'T22_STORAGE_WINDOW_AGREED' '$HERE/flows.sh'"

# A release someone else switched on: all refuses and touches nothing.
all_refuses_on_release() {
  HELM_VALUES='{"flowMonitoring":{"enabled":true,"internalRanges":["10.0.0.0/8"],"agent":{"image":"q@sha256:'$DIGEST'"}}}' run "" all
  local rc=0
  grep -q "refusing" "$d/out" || rc=1
  ! grep -Eq "^helm .*upgrade" "$d/calls" || rc=1
  ! grep -Eq "delete|apply|create" "$d/calls" || rc=1
  rm -r "$d"; return $rc
}
expect "all with flow monitoring already on refuses, with no helm upgrade and no traceflow down" all_refuses_on_release
# down without the record that this run switched it on leaves the chart alone.
down_leaves_foreign_release() {
  run "" down; local rc=0
  ! grep -Eq "^helm .*upgrade" "$d/calls" || rc=1
  rm -r "$d"; return $rc
}
expect "down without the switched-on record does not switch the chart off" down_leaves_foreign_release
helm_null() {
  HELM_VALUES=null run "" up; local rc=1
  grep -q "refusing" "$d/out" && ! grep -q Traceback "$d/out" && rc=0
  rm -r "$d"; return $rc
}
expect "up prints a refusing line, not a traceback, when helm returns null" helm_null

for step in up check down all; do
  expect "$step refuses a tf-e2e namespace it did not make" refuses "someone-else" "$step" "did not make"
done
expect "all runs down when up fails" cleans_up
expect "down switches the feature off before it deletes the VMs" switches_off_first
expect "every oc call has --context and every helm call --kube-context" pins_context
expect "helm upgrades keep the release values (--reuse-values)" keeps_values

# The three T22 checks of the final fix wave, run on sample answers.
fixwave_fn() { eval "$(sed -n '/^js()/p;/^drops_verdict()/,/^}/p;/^restart_gap()/p' "$HERE/flows.sh")"; }
drops_judged() {
  ( fixwave_fn
    echo '{"agentDroppedFlows":{"w1":0,"w2":0},"agentMetricsErrors":{}}' | drops_verdict w1 w2 >/dev/null || exit 1
    echo '{"agentDroppedFlows":{"w1":0,"w2":4},"agentMetricsErrors":{}}' | drops_verdict w1 w2 >/dev/null && exit 1
    echo '{"agentDroppedFlows":{"w1":0},"agentMetricsErrors":{}}' | drops_verdict w1 w2 >/dev/null && exit 1
    echo '{"agentDroppedFlows":{"w1":0,"w2":0},"agentMetricsErrors":{"w2":"refused"}}' | drops_verdict w1 w2 >/dev/null && exit 1
    exit 0 )
}
gap_judged() {
  ( fixwave_fn
    echo '{"gaps":[{"node":"w1","reason":"collector not running"}]}' | restart_gap || exit 1
    echo '{"gaps":[{"node":"w1","reason":"agent not ready"}]}' | restart_gap && exit 1
    exit 0 )
}
expect "(1c) passes only when every worker's dropped-flow count was read and is 0" drops_judged
expect "(6) finds the \"collector not running\" gap of the restart" gap_judged
expect "(7d) times the 7-day window for each test VM and top talkers, with room past the BFF's 60 s" sh -c "grep -q '^step7d()' '$HERE/flows.sh' && grep -q -- '--max-time 90' '$HERE/flows.sh' && grep -q 'step6 step7d' '$HERE/flows.sh'"

expect "(9) waits for an agent process to exit before judging it a leftover" sh -c "grep -q '^agent_gone()' '$HERE/flows.sh' && grep -q 'wait_for 120 agent_gone' '$HERE/flows.sh'"

# q retries an empty or non-JSON reply (a dropped BFF connection), and when it still fails says
# "BFF unreachable", which has_row keeps apart from "no row".
bff_fns() { sed -n "/^js()/p;/^q() {/,/^}/p;/^vmrows()/p;/^has_row() {/,/^}/p" "$HERE/flows.sh"; }
# bff_run <good after N calls, 0 = never> <command>: stub curl; prints output, calls in $Q_CALLS.
bff_run() {
  d=$(mktemp -d); mkdir "$d/bin"
  printf '#!/bin/sh\necho x >> "%s/calls"\nn=$(wc -l < "%s/calls")\n[ %s != 0 ] && [ "$n" -ge %s ] && echo "{\\"rows\\":[]}"\nexit 0\n' "$d" "$d" "$1" "$1" > "$d/bin/curl"
  chmod +x "$d/bin/curl"
  BFF_OUT=$(PATH="$d/bin:$PATH" WORK="$d" PORT=1 NS=n Q_RETRY_PAUSE=0 bash -c '
    eval "$(sed -n "/^js()/p;/^q() {/,/^}/p;/^vmrows()/p;/^has_row() {/,/^}/p" "'"$HERE"'/flows.sh")"
    '"$2"'' 2>&1)
  Q_CALLS=$(wc -l < "$d/calls" | tr -d ' ')
  rm -r "$d"
}
bff_run 2 'q status'
[ "$Q_CALLS" = 2 ] && printf '%s' "$BFF_OUT" | grep -q '"rows"' && ok "q: an empty reply is retried and then succeeds" || no "q: an empty reply is retried and then succeeds"
bff_run 0 'q status; echo "rc=$?"'
[ "$Q_CALLS" = 3 ] && printf '%s' "$BFF_OUT" | grep -q 'BFF unreachable' && printf '%s' "$BFF_OUT" | grep -q 'rc=1' && ok "q: gives up after three tries with BFF unreachable" || no "q: gives up after three tries with BFF unreachable"
bff_run 0 'has_row tf-a 1.2.3.4 8080; echo "rc=$?"'
printf '%s' "$BFF_OUT" | grep -q 'BFF unreachable' && ! printf '%s' "$BFF_OUT" | grep -q 'Traceback' && ok "has_row: an unreachable BFF is named, with no traceback" || no "has_row: an unreachable BFF is named, with no traceback"
bff_run 1 'has_row tf-a 1.2.3.4 8080; echo "rc=$?"'
printf '%s' "$BFF_OUT" | grep -q 'no row' && ! printf '%s' "$BFF_OUT" | grep -q 'BFF unreachable' && ok "has_row: an answered query with no matching row says no row" || no "has_row: an answered query with no matching row says no row"

# wait_for keeps the last error of the command so check can print it.
wait_prints_last_error() {
  d=$(mktemp -d)
  out=$(WAIT_FOR_ERR="$d/err" bash -c '
    . "'"$HERE"'/lib.sh"; sleep() { :; }
    failing() { echo "BFF unreachable: boom" >&2; return 1; }
    check "row check" wait_for 0 failing' 2>&1)
  rm -r "$d"
  printf '%s' "$out" | grep -q 'FAIL  row check' && printf '%s' "$out" | grep -q 'last error: BFF unreachable: boom'
}
expect "check prints the last error of a failed wait_for" wait_prints_last_error

echo "== result: $PASSED passed, $FAILED failed"
[ "$FAILED" = 0 ]
