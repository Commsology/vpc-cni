import React, { useEffect, useState } from 'react';
import {
  DrawerPanelContent,
  DrawerHead,
  DrawerActions,
  DrawerCloseButton,
  Title,
  Divider,
  DescriptionList,
  DescriptionListGroup,
  DescriptionListTerm,
  DescriptionListDescription,
} from '@patternfly/react-core';
import {
  SelectedResource,
  NODE_TYPES,
  NetworkNodeData,
  GatewayData,
  FloatingIPData,
  LoadBalancerData,
  PARData,
  SubnetNodeData,
  RouteEntry,
} from '../types';
import { HealthBadge } from '../../health/HealthBadge';
import { pathStateHealth, stateCountsText } from '../../health/topologyHealth';
import { Link } from 'react-router-dom-v5-compat';
import { apiClient } from '../../api/client';

const MANAGEMENT_LABEL: Record<NetworkNodeData['management'], string> = {
  managed: 'Managed',
  'managed-adopted': 'Managed (adopted subnet)',
  'not-managed': 'Not managed',
  layer2: 'Layer2 (no VPC side)',
  pod: 'Cluster pod network',
  other: 'Other networks',
};

interface DetailPanelProps {
  resource: SelectedResource;
  onClose: () => void;
}

type Loaded<T> = { status: 'loading' } | { status: 'unavailable' } | { status: 'error' } | { status: 'ready'; value: T };

// Gateway metrics and the VPC route table are fetched when the panel opens,
// never with the map, so they do not delay the first draw.
// It loads again when `deps` change, so a panel reused for another resource never shows the old one's data.
function useOnOpen<T>(load: () => Promise<T | undefined>, deps: unknown[]): Loaded<T> {
  const [state, setState] = useState<Loaded<T>>({ status: 'loading' });
  useEffect(() => {
    let cancelled = false;
    setState({ status: 'loading' });
    load().then(
      (value) => {
        if (!cancelled) setState(value === undefined ? { status: 'unavailable' } : { status: 'ready', value });
      },
      () => {
        if (!cancelled) setState({ status: 'error' });
      },
    );
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, deps);
  return state;
}

const ROUTER_HEALTH_WORDS: Record<string, string> = { ok: 'Healthy', warning: 'Warning', critical: 'Critical' };

const formatUptime = (seconds: number): string => `${Math.floor(seconds / 3600)}h ${Math.floor((seconds % 3600) / 60)}m`;

const GatewayMetrics: React.FC<{ name: string; namespace: string }> = ({ name, namespace }) => {
  const metrics = useOnOpen(async () => {
    const resp = await apiClient.getNetworkGatewayMetricsSummary(name, namespace);
    return resp.data?.metricsEnabled
      ? (resp.data as { uptimeSeconds: number; conntrackPct: number; status?: string; reasons?: string[] })
      : undefined;
  }, [name, namespace]);
  if (metrics.status === 'loading') return <DLRow term="Metrics" value="Loading" />;
  if (metrics.status === 'error') return <DLRow term="Metrics" value="Could not load metrics" />;
  if (metrics.status === 'unavailable') return <DLRow term="Metrics" value="Metrics not available" />;
  return (
    <>
      <DLRow term="Router health" value={ROUTER_HEALTH_WORDS[metrics.value.status ?? 'ok'] ?? 'Healthy'} />
      {(metrics.value.reasons ?? []).map((reason) => (
        <DLRow key={reason} term="" value={reason} />
      ))}
      <DLRow term="Uptime" value={formatUptime(metrics.value.uptimeSeconds)} />
      <DLRow term="Conntrack" value={`${Math.round(metrics.value.conntrackPct * 10) / 10}%`} />
    </>
  );
};

const RouterRoutes: React.FC = () => {
  const routes = useOnOpen<RouteEntry[]>(async () => {
    const tables = await apiClient.listRoutingTables();
    if (!tables.data) return undefined;
    if (tables.data.length === 0) return [];
    const table = tables.data.find((rt) => rt.isDefault) || tables.data[0];
    const resp = await apiClient.listRoutes(table.id);
    return resp.data?.map((r) => ({ destination: r.destination, nextHop: r.nextHop, action: r.action, zone: r.zone, priority: r.priority }));
  }, []);
  if (routes.status === 'loading') return <DLRow term="VPC routes" value="Loading" />;
  if (routes.status === 'error') return <DLRow term="VPC routes" value="Could not load VPC routes" />;
  if (routes.status === 'unavailable') return <DLRow term="VPC routes" value="VPC routes unavailable" />;
  if (routes.value.length === 0) return null;
  return (
    <>
      <Divider style={{ margin: '8px 0' }} />
      <Title headingLevel="h4">VPC Routes ({routes.value.length})</Title>
      <div style={{ fontSize: 12 }}>
        {routes.value.map((r, i) => (
          <div key={i} style={{ display: 'flex', gap: 8, padding: '2px 0' }}>
            <code style={{ color: '#e0e0e0' }}>{r.destination}</code>
            <span style={{ color: '#8a8a8a' }}>&rarr;</span>
            <code style={{ color: r.nextHop ? '#73bcf7' : '#8a8a8a' }}>{r.nextHop || '-'}</code>
            <span style={{ color: '#8a8a8a', fontSize: 11 }}>{r.action}</span>
          </div>
        ))}
      </div>
    </>
  );
};

const DetailPanel: React.FC<DetailPanelProps> = ({ resource, onClose }) => {
  const { type, data } = resource;

  const renderGatewayDetails = (d: GatewayData) => (
    <>
      <DLRow term="Mode" value={d.mode} />
      <DLRow term="Namespace" value={d.namespace} />
      <DLRow term="Uplink network" value={d.uplinkNetwork} />
      {d.floatingIp && <DLRow term="Floating IP" value={d.floatingIp} mono />}
      {d.parCidr && <DLRow term="PAR CIDR" value={d.parCidr} mono />}
      {d.networks.length > 0 && (
        <>
          <Divider style={{ margin: '8px 0' }} />
          <Title headingLevel="h4">Attached Networks</Title>
          {d.networks.map((net, i) => (
            <DLRow key={i} term="Network" value={net.name} />
          ))}
        </>
      )}
      <Divider style={{ margin: '8px 0' }} />
      <GatewayMetrics name={d.name} namespace={d.namespace} />
    </>
  );

  const renderSubnetDetails = (d: SubnetNodeData) => (
    <>
      <DLRow term="Subnet ID" value={d.subnetId} mono />
      <DLRow term="CIDR" value={d.cidr} mono />
      <DLRow
        term="Public Gateway"
        value={d.publicGatewayId === undefined ? undefined : d.publicGatewayName || d.publicGatewayId || 'None'}
      />
      <DLRow term="Network ACL" value={d.networkAclName ? `${d.networkAclName} (not evaluated)` : undefined} />
    </>
  );

  const renderNetworkDetails = (d: NetworkNodeData) => (
    <>
      <DLRow term="Management" value={MANAGEMENT_LABEL[d.management]} />
      {d.kind !== 'Pod' && <DLRow term="Resource" value={d.kind} />}
      <DLRow term="Type" value={d.typeLabel} />
      {(d.management === 'managed' || d.management === 'managed-adopted') && (
        <DLRow term="Subnet" value={d.provisioned ? 'Created' : 'None'} />
      )}
      <DLRow term="VMs" value={String(d.vmCount)} />
      {d.isUplink && <DLRow term="Role" value="Gateway uplink network" />}
    </>
  );

  const renderNetworkRollup = (d: NetworkNodeData) => (
    <DescriptionListGroup>
      <DescriptionListTerm>Rollup</DescriptionListTerm>
      <DescriptionListDescription>
        <HealthBadge status={pathStateHealth(d.rollupState)} />
        {stateCountsText(d.stateCounts) && (
          <div style={{ fontSize: 12, color: '#8a8a8a', marginTop: 4 }}>VMs on this network: {stateCountsText(d.stateCounts)}</div>
        )}
      </DescriptionListDescription>
    </DescriptionListGroup>
  );

  const renderFIPDetails = (d: FloatingIPData) => (
    <>
      <DLRow term="Address" value={d.address} mono />
      <DLRow term="Gateway" value={d.gatewayName} />
    </>
  );

  const renderLoadBalancerDetails = (d: LoadBalancerData) => (
    <>
      <DLRow term="Namespace" value={d.namespace} />
      <DLRow term="Who connects" value={d.exposure === 'public' ? 'Internet' : d.exposure === 'vpc' ? 'VPC' : d.exposure} />
      <DLRow term="Address" value={d.address} mono />
      <DLRow term="Member VMs" value={String(d.memberCount)} />
      <DescriptionListGroup>
        <DescriptionListTerm>Details</DescriptionListTerm>
        <DescriptionListDescription>
          <Link to={`/vpc-networking/load-balancers/${encodeURIComponent(d.name)}?namespace=${encodeURIComponent(d.namespace)}`}>
            Open the load balancer
          </Link>
        </DescriptionListDescription>
      </DescriptionListGroup>
    </>
  );

  const renderPARDetails = (d: PARData) => (
    <>
      <DLRow term="CIDR" value={d.cidr} mono />
      <DLRow term="Gateway" value={d.gatewayName} />
    </>
  );

  const typeLabel: Record<string, string> = {
    [NODE_TYPES.NETWORK]: 'Network',
    [NODE_TYPES.GATEWAY]: 'Network Gateway',
    [NODE_TYPES.FLOATING_IP]: 'Floating IP',
    [NODE_TYPES.PAR]: 'Public Address Range',
    [NODE_TYPES.LOAD_BALANCER]: 'Load balancer',
    [NODE_TYPES.SUBNET]: 'VPC Subnet',
    [NODE_TYPES.VPC_ROUTER]: 'VPC Router',
  };

  // A network this tool does not manage has no VPC side to judge, so it gets no health badge.
  const healthState =
    type === NODE_TYPES.NETWORK && (data as NetworkNodeData).management === 'not-managed'
      ? undefined
      : 'state' in data && data.state !== 'none'
        ? data.state
        : undefined;

  return (
    <DrawerPanelContent widths={{ default: 'width_33' }}>
      <DrawerHead>
        <Title headingLevel="h2">
          {typeLabel[type] || type}
        </Title>
        <DrawerActions>
          <DrawerCloseButton onClick={onClose} />
        </DrawerActions>
      </DrawerHead>
      <Divider />
      <div style={{ padding: 16, overflowY: 'auto' }}>
        <DescriptionList isCompact>
          {healthState && (
            <DescriptionListGroup>
              <DescriptionListTerm>Health</DescriptionListTerm>
              <DescriptionListDescription>
                <HealthBadge status={pathStateHealth(healthState)} />
              </DescriptionListDescription>
            </DescriptionListGroup>
          )}
          {type === NODE_TYPES.NETWORK && (data as NetworkNodeData).management !== 'not-managed' && renderNetworkRollup(data as NetworkNodeData)}

          {type === NODE_TYPES.GATEWAY && renderGatewayDetails(data as GatewayData)}
          {type === NODE_TYPES.NETWORK && renderNetworkDetails(data as NetworkNodeData)}
          {type === NODE_TYPES.FLOATING_IP && renderFIPDetails(data as FloatingIPData)}
          {type === NODE_TYPES.PAR && renderPARDetails(data as PARData)}
          {type === NODE_TYPES.LOAD_BALANCER && renderLoadBalancerDetails(data as LoadBalancerData)}
          {type === NODE_TYPES.SUBNET && renderSubnetDetails(data as SubnetNodeData)}
          {type === NODE_TYPES.VPC_ROUTER && <RouterRoutes />}
        </DescriptionList>
      </div>
    </DrawerPanelContent>
  );
};

/** Helper: single description list row */
const DLRow: React.FC<{ term: string; value?: string; mono?: boolean }> = ({ term, value, mono }) => {
  if (!value) return null;
  return (
    <DescriptionListGroup>
      <DescriptionListTerm>{term}</DescriptionListTerm>
      <DescriptionListDescription>
        {mono ? <code>{value}</code> : value}
      </DescriptionListDescription>
    </DescriptionListGroup>
  );
};

export default DetailPanel;
