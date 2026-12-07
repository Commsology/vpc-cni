# Evidence: Alert on gateway and site link faults with ROVS VPC CNI Lite

Source: the page `docs/tutorials/rovs/15-alerts.md` before the rewrite; `deploy/helm/rovs-vpc-cni-lite/values.yaml` (alerts, gatewayMetrics, operatorMetrics blocks) and templates `alerts.yaml`, `operator-metrics-scrape.yaml`, `scheduled-traces.yaml`; the private lab test plan (not published) ("Gateway metrics (#318)", live checks on the DR cluster, 3 Nov 2026, Helm rev 41).

## Alert table
- **Statement:** the eight alerts, thresholds and levels in table 1; the two saved-trace alerts in table 2.
- **Source:** old page "What fires" and "Saved traces". Not re-read in `alerts.yaml`.
- **Gap:** thresholds (80 %, 95 %, minutes) not compared with the template.

## Chart values
- **Statement:** `alerts.enabled`, `conntrackWarnRatio`, `conntrackCriticalRatio`, `interfaceErrorsPerSecond`; `scheduledTraces.enabled/interval/traces`; proto `tcp`, `udp` or `icmp`; port required for tcp and udp.
- **Source:** values.yaml (checked). Interval at least one minute and at most 50 traces: old page only.

## Router metrics
- **Statement:** the PodMonitor is made per gateway namespace for gateways that set `spec.metrics.enabled`.
- **Source:** values.yaml comment on `gatewayMetrics`; test plan "Gateway metrics (#318)" (both router pods scraped, status ok on DR).
- **Constructed:** the `oc patch vng ... {"spec":{"metrics":{"enabled":true}}}` command; the field path comes from the old page ("Set `spec.metrics.enabled`"). Not captured from a run.

## Operator metrics
- **Statement:** Service, ServiceMonitor, service account with token Secret, `metrics-reader` binding; the token check is the control.
- **Source:** old page; `operator-metrics-scrape.yaml` names (`<release>-operator-metrics`, `<release>-operator`, `<release>-metrics-scraper`) checked.

## Checks in steps 1 to 3
- **Statement:** `oc get prometheusrule <release>-alerts`, `oc get podmonitor`, `oc get servicemonitor` list the objects.
- **Source:** names from `alerts.yaml` and `operator-metrics-scrape.yaml`. The page states no output; none captured. The release namespace `rovs-vpc-cni-lite` is the one used in `docs/tutorials/README.md`.

## Saved-trace runner
- **Statement:** own deployment, read-only account, non-root, audit lines.
- **Source:** old page "Who runs it"; `scheduled-traces.yaml` has the ServiceAccount, ClusterRole and Role named in the old page (not read line by line).

## Gaps
- No live run of the saved traces or of the eight alerts firing is recorded in the test plan.
- The cross-link to `docs/operations/gateway-failover.md` uses its current title.

## Commands checked against the chart, not run
- Every `--set` key (`alerts.enabled`, `alerts.scheduledTraces.enabled`, `.interval`, `.traces`, `gatewayMetrics.podMonitor.enabled`, `operatorMetrics.scrape.enabled`) exists in `values.yaml`. The trace fields `name`, `src`, `dst`, `proto`, `port` match the `values.yaml` comment. The 50-trace and one-minute limits match `MaxTraces` in `cmd/bff/internal/scheduledtrace/scheduledtrace.go` and `minTraceInterval` in `cmd/bff/scheduled.go`. The object names `<release>-alerts` (PrometheusRule) and `<release>-operator` (ServiceMonitor) match the templates, and `spec.metrics.enabled` exists in the `VPCNetworkGateway` CRD. The alert thresholds were not compared with `alerts.yaml`. None of these commands was run for this page.
