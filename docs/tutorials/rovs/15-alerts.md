# Alert on gateway and site link faults with ROVS VPC CNI

Switch on the alert rules for gateways, gateway high availability and multi-site links, feed them metrics, and add saved traces that alert on a blocked path.

By the end of this tutorial you will have:

- the alert rules for gateways, gateway high availability and site links in the cluster as a `PrometheusRule`;
- router metrics and operator metrics scraped by the monitoring stack, so the rules have data;
- an optional saved trace that the cluster re-runs on a schedule and alerts on when the path is blocked.

![Diagram: User workload monitoring scrapes the router metrics of the gateway pods through a PodMonitor, the operator metrics through a ServiceMonitor, and the results of the saved-trace runner. It evaluates the alert rules in the PrometheusRule against these metrics.](../../images/15-alerts.drawio.svg)

[Download the diagram](../../images/15-alerts.drawio.svg) to open and edit it in draw.io. Grey labels were there before this tutorial. Bold labels are created here.

1. The alert rules, a `PrometheusRule` (step 1).
2. The router metrics of each gateway, scraped through a PodMonitor (step 2).
3. The operator's metrics, scraped through a ServiceMonitor (step 3).
4. The saved-trace runner, which re-runs the traces you list (step 4).

## Before you begin

- The operator is installed with the Helm chart `deploy/helm/rovs-vpc-cni-lite` in release `rovs-vpc-cni-lite`, as in [Prepare a ROVS cluster for the VPC CNI operator](00-prerequisites.md).
- The cluster has a monitoring stack that supplies the `PrometheusRule` kind. On OpenShift that is user workload monitoring.
- At least one `VPCNetworkGateway` exists. [Route a ROVS Layer2 VM to the internet through a gateway](02-l2-gateway-egress.md) creates one.
- `<context>` is the kube context of the cluster, `<gateway>` is the name of a gateway and `<namespace>` is its namespace.

## Terms used in this tutorial

- **Alert rule:** an expression over metrics, with a duration and a level, that raises an alert when it holds for that long.
- **`PrometheusRule`:** the Kubernetes kind that holds alert rules for the monitoring stack.
- **User workload monitoring:** the OpenShift monitoring stack for applications. It scrapes only the `PodMonitor` and `ServiceMonitor` objects of the namespace they sit in.
- **`PodMonitor` and `ServiceMonitor`:** Kubernetes kinds that tell the monitoring stack which pods or services to scrape for metrics.
- **Conntrack:** the connection table of the Linux kernel. A router pod uses it to track NAT and firewall state.
- **HA gateway:** a gateway with a standby router pod that takes over when the active one fails.
- **Site link:** a connection between two sites of a multi-site setup. It needs two connections attached.
- **Saved trace:** a source, a target and a kind of packet that the cluster re-judges on a schedule from the rules. No packet is sent.
- **Service account token:** the credential a pod uses to call the Kubernetes API. The operator's metrics endpoint answers only a caller whose token may `get` `/metrics`.

## What the rules watch

Table 1 lists the alerts that step 1 adds.

| Alert | When | Level |
|-------|------|-------|
| `GatewayConntrackHigh` | connection table over 80 % for 10 minutes | warning |
| `GatewayConntrackFull` | connection table over 95 % for 5 minutes | critical |
| `GatewayInterfaceErrors` | errors or dropped packets on a gateway interface for 10 minutes | warning |
| `GatewayRestarted` | a router restarted more than once in 30 minutes | warning |
| `GatewayMetricsMissing` | a router pod's metrics not scraped for 10 minutes | warning |
| `GatewayHAStandbyNotReady` | an HA gateway has had no ready standby for 10 minutes | warning |
| `SiteLinkDown` | a site link has not had both connections attached for 5 minutes | critical |
| `SiteVPNConnectionDown` | a site VPN connection down for 5 minutes | warning |

Table 1. Alerts for gateways, high availability and site links.

The first five read the router's own metrics, so they need step 2. The next three read the operator's metrics, so they need step 3. The limits are chart values under `alerts`: `conntrackWarnRatio`, `conntrackCriticalRatio` and `interfaceErrorsPerSecond`.

## Step 1: Switch the alert rules on

Alerts are off by default. This command sets `alerts.enabled` and keeps every other value of the release.

```bash
helm upgrade rovs-vpc-cni-lite deploy/helm/rovs-vpc-cni-lite --reuse-values \
  --set alerts.enabled=true --kube-context <context>
```

Check that the `PrometheusRule` exists in the release namespace.

```bash
oc --context <context> -n rovs-vpc-cni-lite get prometheusrule <release>-alerts
```

The command lists one object named `<release>-alerts`.

## Step 2: Let the monitoring stack scrape the routers

The first five alerts read metrics that a router exports when the gateway asks for them. `spec.metrics.enabled` on the gateway turns the export on. `gatewayMetrics.podMonitor.enabled=true` makes the operator create a `PodMonitor` in the namespace of each gateway that sets `spec.metrics.enabled`, because user workload monitoring scrapes only a `PodMonitor` of its own namespace.

```bash
oc --context <context> -n <namespace> patch vng <gateway> --type merge \
  -p '{"spec":{"metrics":{"enabled":true}}}'
helm upgrade rovs-vpc-cni-lite deploy/helm/rovs-vpc-cni-lite --reuse-values \
  --set gatewayMetrics.podMonitor.enabled=true --kube-context <context>
```

Check that the gateway namespace has a `PodMonitor`.

```bash
oc --context <context> -n <namespace> get podmonitor
```

The list holds one `PodMonitor` for the gateway.

## Step 3: Let the monitoring stack scrape the operator

The next three alerts read the operator's metrics. `operatorMetrics.scrape.enabled=true` makes a Service and a ServiceMonitor for the operator. It also makes a service account for the scrape, with a token Secret, and binds the `metrics-reader` role to it, because OpenShift user workload monitoring refuses a token file. The endpoint answers only a caller whose token may `get` `/metrics`. The scraper cannot verify the operator's self-made certificate, so the token check is the control.

```bash
helm upgrade rovs-vpc-cni-lite deploy/helm/rovs-vpc-cni-lite --reuse-values \
  --set operatorMetrics.scrape.enabled=true --kube-context <context>
```

Check that the release namespace has the `ServiceMonitor` for the operator.

```bash
oc --context <context> -n rovs-vpc-cni-lite get servicemonitor
```

The list holds a `ServiceMonitor` named `<release>-operator`.

## Step 4: Add saved traces (optional)

A saved trace names a source, a target and a kind of packet. The cluster re-runs it on a schedule and raises an alert when the path is blocked, so a policy change that cuts a path you rely on shows within minutes.

`alerts.scheduledTraces.interval` is the time between runs. It is at least one minute. `alerts.scheduledTraces.traces` lists at most 50 traces. Each trace has `name`, `src`, `dst`, `proto` (`tcp`, `udp` or `icmp`) and `port` (required for `tcp` and `udp`). `src` and `dst` are `namespace/vm`, `namespace/vm/interface` or one address.

```bash
helm upgrade rovs-vpc-cni-lite deploy/helm/rovs-vpc-cni-lite --reuse-values \
  --set alerts.enabled=true --set alerts.scheduledTraces.enabled=true \
  --set alerts.scheduledTraces.interval=5m \
  --set-json 'alerts.scheduledTraces.traces=[{"name":"web-to-db","src":"apps/web","dst":"apps/db","proto":"tcp","port":5432}]' \
  --kube-context <context>
```

A trace is judged from the rules, the same as the console's trace. No packet is sent. Table 2 lists the two alerts that saved traces add.

| Alert | When | Level |
|-------|------|-------|
| `SavedTraceBlocked` | a saved trace has found its path blocked for 5 minutes | critical |
| `SavedTraceFailed` | a saved trace could not run for 15 minutes: a name that no longer exists, or data it cannot read | warning |

Table 2. Alerts for saved traces.

A path that the trace cannot decide, because a hop cannot be checked, is not blocked and does not alert. It shows as `scheduled_trace_cannot_tell`.

## How the saved-trace runner is secured

The BFF image runs in another mode as its own deployment, under its own service account. The account can only read: the objects a trace judges (networks, VMs, gateways, policies, pods and namespaces), and one Secret, the VPC credentials, by name. It holds no right to change anything in the cluster, to read other Secrets, or to use a pod. Its container is non-root with a read-only root filesystem and no added capabilities. Only the monitoring namespaces may reach its metrics port.

The schedule is a chart value, so only whoever can upgrade the release can set it. The runner writes the configured traces to its log when it starts, and every change of a trace's verdict. Both lines are marked `"audit":true`.

The runner holds the VPC API key, because a trace reads the VPC's network ACLs and routes. Its code only reads them, but the key is the same one the console uses.

## Next steps

To switch alerts off, set `alerts.enabled=false` and run the `helm upgrade` command again.

- [Trace a VM network path with the ROVS VPC CNI console](16-traceflow.md) runs the same kind of trace from the console, on demand.
- [Understand failover for VPC CNI network gateways](../../operations/gateway-failover.md) covers the standby that `GatewayHAStandbyNotReady` watches.

## Where these come from

- OpenShift, monitoring for user-defined projects: [https://docs.openshift.com/container-platform/latest/observability/monitoring/enabling-monitoring-for-user-defined-projects.html](https://docs.openshift.com/container-platform/latest/observability/monitoring/enabling-monitoring-for-user-defined-projects.html)
- Prometheus, alerting rules: [https://prometheus.io/docs/prometheus/latest/configuration/alerting_rules/](https://prometheus.io/docs/prometheus/latest/configuration/alerting_rules/)
