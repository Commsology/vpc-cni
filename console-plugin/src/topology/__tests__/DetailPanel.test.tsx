import React from 'react';
import { render, screen } from '@testing-library/react';
import '@testing-library/jest-dom';
import { Drawer, DrawerContent } from '@patternfly/react-core';
import DetailPanel from '../components/DetailPanel';
import { apiClient } from '../../api/client';
import {
  NODE_TYPES,
  NetworkNodeData,
  GatewayData,
  SubnetNodeData,
  VPCRouterData,
  SelectedResource,
} from '../types';

jest.mock('../../api/client', () => ({
  apiClient: {
    getNetworkGatewayMetricsSummary: jest.fn(),
    listRoutingTables: jest.fn(),
    listRoutes: jest.fn(),
  },
}));

const networkData = (overrides: Partial<NetworkNodeData> = {}): NetworkNodeData => ({
  nodeType: NODE_TYPES.NETWORK,
  networkId: 'cudn/localnet-1',
  name: 'localnet-1',
  kind: 'CUDN',
  topologyKind: 'localnet',
  management: 'managed',
  provisioned: true,
  vmCount: 6,
  isUplink: false,
  state: 'ready',
  rollupState: 'attention',
  stateCounts: { attention: 1, ready: 6 },
  typeLabel: 'LocalNet',
  vlan: '190',
  subnetName: 'localnet-1-sn',
  subnetSource: 'managed',
  cidr: '10.0.1.0/24',
  gatewayName: '',
  ...overrides,
});

const gatewayResource: SelectedResource = {
  id: 'gw/gws/gw-1',
  type: NODE_TYPES.GATEWAY,
  pathNodeIds: [],
  data: {
    nodeType: NODE_TYPES.GATEWAY,
    name: 'gw-1',
    namespace: 'gws',
    mode: 'Gateway',
    networks: [],
    connectedSubnetIds: [],
    state: 'ready',
  } as GatewayData,
};

const renderPanel = (resource: SelectedResource) =>
  render(
    <Drawer isExpanded>
      <DrawerContent panelContent={<DetailPanel resource={resource} onClose={jest.fn()} />}>
        <div />
      </DrawerContent>
    </Drawer>,
  );

beforeEach(() => {
  jest.clearAllMocks();
  (apiClient.getNetworkGatewayMetricsSummary as jest.Mock).mockResolvedValue({ data: { metricsEnabled: false } });
  (apiClient.listRoutingTables as jest.Mock).mockResolvedValue({ data: [] });
  (apiClient.listRoutes as jest.Mock).mockResolvedValue({ data: [] });
});

describe('DetailPanel rollup row', () => {
  it('shows Health (own), Rollup, and the count of each state on the network', () => {
    renderPanel({
      id: 'cudn/localnet-1',
      type: NODE_TYPES.NETWORK,
      data: networkData({ vmCount: 2, stateCounts: { attention: 1, ready: 2 } }),
      pathNodeIds: [],
    });
    expect(screen.getByText('Health')).toBeInTheDocument();
    expect(screen.getByText('OK')).toBeInTheDocument(); // own state badge
    expect(screen.getByText('Rollup')).toBeInTheDocument();
    expect(screen.getByText('Blocked')).toBeInTheDocument(); // rollup badge
    expect(screen.getByText('VMs on this network: 1 Blocked, 2 OK')).toBeInTheDocument();
    expect(screen.queryByText(/Worst of/)).not.toBeInTheDocument();
  });

  it('shows no VM count line for a network with no VMs', () => {
    renderPanel({ id: 'n', type: NODE_TYPES.NETWORK, data: networkData({ vmCount: 0, stateCounts: {} }), pathNodeIds: [] });
    expect(screen.queryByText(/on this network/)).not.toBeInTheDocument();
  });

  it('lists the counts worst first and leaves out states with none', () => {
    renderPanel({
      id: 'n',
      type: NODE_TYPES.NETWORK,
      data: networkData({ rollupState: 'warning', stateCounts: { ready: 3, na: 1, warning: 2 } }),
      pathNodeIds: [],
    });
    expect(screen.getByText('VMs on this network: 2 Warning, 1 Not checked, 3 OK')).toBeInTheDocument();
  });

  it('shows the management label, and no health or rollup, for a network this tool does not manage', () => {
    renderPanel({
      id: 'n',
      type: NODE_TYPES.NETWORK,
      data: networkData({ management: 'not-managed', state: 'na', rollupState: 'na' }),
      pathNodeIds: [],
    });
    expect(screen.getByText('Not managed')).toBeInTheDocument();
    expect(screen.queryByText('Health')).not.toBeInTheDocument();
    expect(screen.queryByText('Rollup')).not.toBeInTheDocument();
  });

  it('makes no claim about the subnet of a network this tool does not manage', () => {
    renderPanel({
      id: 'n',
      type: NODE_TYPES.NETWORK,
      data: networkData({ management: 'not-managed', provisioned: false, state: 'na', rollupState: 'na' }),
      pathNodeIds: [],
    });
    expect(screen.queryByText('Subnet')).not.toBeInTheDocument();
    expect(screen.queryByText('None')).not.toBeInTheDocument();
  });
});

describe('DetailPanel network resource', () => {
  it('names the resource type, CUDN, and the network type', () => {
    renderPanel({ id: 'n', type: NODE_TYPES.NETWORK, data: networkData(), pathNodeIds: [] });
    expect(screen.getByText('Resource')).toBeInTheDocument();
    expect(screen.getByText('CUDN')).toBeInTheDocument();
    expect(screen.getByText('LocalNet')).toBeInTheDocument();
    expect(screen.queryByText('Kind')).not.toBeInTheDocument();
  });

  it('gives the cluster pod network no resource row', () => {
    renderPanel({
      id: 'pod-network',
      type: NODE_TYPES.NETWORK,
      data: networkData({ kind: 'Pod', typeLabel: 'Pod', management: 'pod', topologyKind: 'layer2' }),
      pathNodeIds: [],
    });
    expect(screen.queryByText('Resource')).not.toBeInTheDocument();
  });
});

describe('DetailPanel subnet/router panels', () => {
  it('renders VPC subnet details with public gateway and the unevaluated ACL', () => {
    renderPanel({
      id: 'subnet/sn1',
      type: NODE_TYPES.SUBNET,
      pathNodeIds: [],
      data: {
        nodeType: NODE_TYPES.SUBNET,
        subnetModelId: 'subnet/sn1',
        name: 'demo2-subnet',
        subnetId: 'sn-abc',
        cidr: '10.240.64.0/24',
        publicGatewayId: 'pgw-fra',
        publicGatewayName: 'pgw-fra',
        networkAclName: 'acl-lan',
        rollupState: 'ready',
      } as SubnetNodeData,
    });
    expect(screen.getByText('VPC Subnet')).toBeInTheDocument();
    expect(screen.getByText('pgw-fra')).toBeInTheDocument();
    expect(screen.getByText('acl-lan (not evaluated)')).toBeInTheDocument();
  });

  it('fetches the VPC routes only when the router panel opens', async () => {
    (apiClient.listRoutingTables as jest.Mock).mockResolvedValue({ data: [{ id: 'rt1', name: 'default', isDefault: true }] });
    (apiClient.listRoutes as jest.Mock).mockResolvedValue({
      data: [{ id: 'r1', destination: '0.0.0.0/0', nextHop: '10.0.0.5', action: 'deliver', zone: 'eu-de-1', priority: 2 }],
    });
    expect(apiClient.listRoutingTables).not.toHaveBeenCalled();
    renderPanel({
      id: 'vpc-router',
      type: NODE_TYPES.VPC_ROUTER,
      pathNodeIds: [],
      data: { nodeType: NODE_TYPES.VPC_ROUTER } as VPCRouterData,
    });
    expect(screen.getByText('VPC Router')).toBeInTheDocument();
    expect(await screen.findByText('0.0.0.0/0')).toBeInTheDocument();
    expect(apiClient.listRoutes).toHaveBeenCalledWith('rt1');
  });

  it('says so when the routes cannot be read', async () => {
    (apiClient.listRoutingTables as jest.Mock).mockResolvedValue({ error: { code: 'X', message: 'nope' } });
    renderPanel({
      id: 'vpc-router',
      type: NODE_TYPES.VPC_ROUTER,
      pathNodeIds: [],
      data: { nodeType: NODE_TYPES.VPC_ROUTER } as VPCRouterData,
    });
    expect(await screen.findByText('VPC routes unavailable')).toBeInTheDocument();
  });
});

describe('DetailPanel gateway panel', () => {
  it('fetches the gateway metrics when it opens and shows them', async () => {
    (apiClient.getNetworkGatewayMetricsSummary as jest.Mock).mockResolvedValue({
      data: { metricsEnabled: true, uptimeSeconds: 7260, conntrackPct: 12.5 },
    });
    renderPanel(gatewayResource);
    expect(apiClient.getNetworkGatewayMetricsSummary).toHaveBeenCalledWith('gw-1', 'gws');
    expect(await screen.findByText('2h 1m')).toBeInTheDocument();
    expect(screen.getByText('12.5%')).toBeInTheDocument();
  });

  it('shows the router health and each reason found', async () => {
    (apiClient.getNetworkGatewayMetricsSummary as jest.Mock).mockResolvedValue({
      data: { metricsEnabled: true, uptimeSeconds: 60, conntrackPct: 85, status: 'warning', reasons: ['connection table 85% full'] },
    });
    renderPanel(gatewayResource);
    expect(await screen.findByText('Warning')).toBeInTheDocument();
    expect(screen.getByText('connection table 85% full')).toBeInTheDocument();
  });

  it('shows Healthy when the router reports no reason', async () => {
    (apiClient.getNetworkGatewayMetricsSummary as jest.Mock).mockResolvedValue({
      data: { metricsEnabled: true, uptimeSeconds: 60, conntrackPct: 3, status: 'ok', reasons: [] },
    });
    renderPanel(gatewayResource);
    expect(await screen.findByText('Healthy')).toBeInTheDocument();
  });

  it('says so when metrics are not enabled', async () => {
    renderPanel(gatewayResource);
    expect(await screen.findByText('Metrics not available')).toBeInTheDocument();
  });

  it('refetches when the panel is reused for another gateway', async () => {
    (apiClient.getNetworkGatewayMetricsSummary as jest.Mock).mockImplementation(async (name: string) => ({
      data: { metricsEnabled: true, uptimeSeconds: name === 'gw-1' ? 3600 : 7200, conntrackPct: 1 },
    }));
    const panel = (r: SelectedResource) => (
      <Drawer isExpanded>
        <DrawerContent panelContent={<DetailPanel resource={r} onClose={jest.fn()} />}>
          <div />
        </DrawerContent>
      </Drawer>
    );
    const { rerender } = render(panel(gatewayResource));
    expect(await screen.findByText('1h 0m')).toBeInTheDocument();
    const second = { ...gatewayResource, id: 'gw/gws/gw-2', data: { ...(gatewayResource.data as GatewayData), name: 'gw-2' } };
    rerender(panel(second));
    expect(await screen.findByText('2h 0m')).toBeInTheDocument();
    expect(apiClient.getNetworkGatewayMetricsSummary).toHaveBeenLastCalledWith('gw-2', 'gws');
  });

  it('shows an error, not Loading, when the metrics fetch throws', async () => {
    (apiClient.getNetworkGatewayMetricsSummary as jest.Mock).mockRejectedValue(new Error('boom'));
    renderPanel(gatewayResource);
    expect(await screen.findByText('Could not load metrics')).toBeInTheDocument();
    expect(screen.queryByText('Loading')).not.toBeInTheDocument();
  });

  it('does not render a VPC Routes section', async () => {
    renderPanel(gatewayResource);
    await screen.findByText('Metrics not available');
    expect(screen.queryByText(/VPC Routes/)).toBeNull();
  });
});
