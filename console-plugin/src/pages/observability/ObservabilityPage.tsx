import React, { useState } from 'react';
import {
  PageSection, Title, Grid, GridItem, Card, CardTitle, CardBody,
  EmptyState, EmptyStateBody, Spinner, Alert, ToggleGroup, ToggleGroupItem, Text, TextVariants,
} from '@patternfly/react-core';
import VPCNetworkingShell from '../../components/VPCNetworkingShell';
import { useObservabilitySummary } from '../../api/hooks';
import { HealthBadge } from '../../health/HealthBadge';
import { formatBps, errorRateState, selectView } from './observabilitySummary';
import ThroughputChart from '../../components/charts/ThroughputChart';
import ConntrackGauge from '../../components/charts/ConntrackGauge';
import DHCPPoolGauge from '../../components/charts/DHCPPoolGauge';
import TraceForm from '../../traceflow/TraceForm';
import TopTalkersSection from '../../flows/TopTalkersSection';

const RANGES = ['1h', '6h', '24h'];

const ObservabilityPage: React.FC = () => {
  const [range, setRange] = useState('1h');
  const { summary, loading, error } = useObservabilitySummary(range);

  return (
    <VPCNetworkingShell>
      <PageSection>
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 16 }}>
          <Title headingLevel="h2" size="lg">Observability</Title>
          <ToggleGroup aria-label="Time range">
            {RANGES.map((rr) => (
              <ToggleGroupItem key={rr} text={rr} isSelected={range === rr} onChange={() => setRange(rr)} />
            ))}
          </ToggleGroup>
        </div>

        {loading && <Spinner />}
        {error && <Alert variant="danger" title="Failed to load observability" isInline>{error.message}</Alert>}

        {!loading && !error && summary && (() => {
          const view = selectView(summary);
          if (view === 'no-thanos') {
            return (
              <EmptyState>
                <Title headingLevel="h3" size="md">Metrics not connected</Title>
                <EmptyStateBody>Observability needs the cluster metrics stack (Thanos). It isn&apos;t connected to this console yet.</EmptyStateBody>
              </EmptyState>
            );
          }
          if (view === 'no-gateways') {
            return (
              <EmptyState>
                <Title headingLevel="h3" size="md">No traffic to observe yet</Title>
                <EmptyStateBody>
                  No Network Gateways are deployed, so there&apos;s no traffic to observe.{' '}
                  <a href="/vpc-networking/network-gateways">Deploy a gateway</a> and its metrics will appear here.
                </EmptyStateBody>
              </EmptyState>
            );
          }
          return (
            <>
              <Grid hasGutter style={{ marginBottom: 16 }}>
                <GridItem span={4}>
                  <Card isCompact><CardTitle>Throughput</CardTitle><CardBody>
                    <Text component={TextVariants.p}>↓ {formatBps(summary.throughput.rxBps)}&nbsp;&nbsp;↑ {formatBps(summary.throughput.txBps)}</Text>
                  </CardBody></Card>
                </GridItem>
                <GridItem span={4}>
                  <Card isCompact><CardTitle>Error rate</CardTitle><CardBody>
                    <HealthBadge status={{ state: errorRateState(summary.errorRate.rxPerSec + summary.errorRate.txPerSec), summary: `${(summary.errorRate.rxPerSec + summary.errorRate.txPerSec).toFixed(2)}/s` }} />
                  </CardBody></Card>
                </GridItem>
                <GridItem span={4}>
                  <Card isCompact><CardTitle>Gateways reporting</CardTitle><CardBody>
                    <span style={{ fontSize: '1.5rem', fontWeight: 600 }}>{summary.gatewaysReporting}</span>
                  </CardBody></Card>
                </GridItem>
              </Grid>

              <div style={{ marginBottom: 16 }}>
                <ThroughputChart
                  data={{
                    name: 'Cluster',
                    rxBps: summary.throughput.rxSeries,
                    txBps: summary.throughput.txSeries,
                    rxPps: [],
                    txPps: [],
                  }}
                />
              </div>

              <Grid hasGutter>
                <GridItem span={6}>
                  <Title headingLevel="h3" size="md">Conntrack pressure</Title>
                  {(summary.conntrack ?? []).length === 0
                    ? <Text component={TextVariants.small}>No data yet</Text>
                    : (summary.conntrack ?? []).map((c) => (
                        <div key={c.gateway} style={{ marginBottom: 12 }}>
                          <Title headingLevel="h4" size="md">{c.gateway}</Title>
                          <ConntrackGauge entries={c.entries} max={c.max} percentage={c.pct * 100} />
                        </div>
                      ))}
                </GridItem>
                <GridItem span={6}>
                  <Title headingLevel="h3" size="md">DHCP pool utilization</Title>
                  {(summary.dhcp ?? []).length === 0
                    ? <Text component={TextVariants.small}>No data yet</Text>
                    : (summary.dhcp ?? []).map((d) => (
                        <div key={d.network} style={{ marginBottom: 12 }}>
                          <DHCPPoolGauge pool={{ name: d.network, activeLeases: d.active, poolSize: d.poolSize, utilization: d.utilizationPct * 100 }} />
                        </div>
                      ))}
                </GridItem>
              </Grid>
            </>
          );
        })()}
      </PageSection>
      <PageSection>
        <TopTalkersSection />
      </PageSection>
      <PageSection>
        <Title headingLevel="h2" size="lg">Trace</Title>
        <Text component={TextVariants.p} style={{ margin: '8px 0 16px' }}>
          Will a packet get from a source to a target? Each rule on the way, in OVN, the gateway and VPC, is checked.
        </Text>
        <TraceForm />
      </PageSection>
    </VPCNetworkingShell>
  );
};

export default ObservabilityPage;
