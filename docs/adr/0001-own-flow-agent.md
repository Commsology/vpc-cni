---
status: accepted
date: 2026-10-29
---

# Flow monitoring ships its own light flow agent, not Red Hat's Network Observability operator

Flow monitoring must show which VM talks to what, and how much, live and for
the past week, counting every connection. A live test on a managed cluster
(2026-10-29) found that only a per-worker eBPF flow agent sees all of it:
VM-to-VM traffic on one worker, VM-to-VM across workers, and traffic to and
from the internet, each connection with its bytes, tied to the VM through its
network interface. The owner chose to ship our own light version of that agent
(the open-source NetObserv eBPF agent image, run by this product's chart), so
customers get flow monitoring with nothing else to install.

## Considered options

- **Red Hat Network Observability operator.** Supported by Red Hat, but the
  customer must install it, and it is heavier to run. Rejected for that reason,
  not because it cannot see the traffic.
- **Read only what already exists (OVS connection table, OVS flow counters,
  VPC flow logs).** Rejected: OVS does not track connections for VM ports that
  no policy selects, its flow counters give only network-card pairs, and VPC
  flow logs cannot see traffic that never leaves a worker.

## Consequences

- Red Hat does not support the agent. We own its fixes and its upgrades.
- The agent runs privileged on every worker and attaches to the worker's
  network interfaces while it runs. Removing it removes the attachments; the
  test confirmed none were left.
- Raw output is large (about 10 MB a minute on a busy worker), so records are
  summed into per-minute totals before they are kept.
- The console's week of history is kept inside the cluster, so the console
  works without any IBM Cloud service. Sending records to IBM Cloud Logs is a
  switch the admin turns on, because Cloud Logs bills for each GB it receives.
