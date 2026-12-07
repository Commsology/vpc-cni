import React from 'react';
import { render, screen } from '@testing-library/react';
import '@testing-library/jest-dom';
import NetworkNode from '../components/NetworkNode';
import { NODE_TYPES, NetworkNodeData } from '../types';

// React Flow's <Handle> requires a zustand store from <ReactFlow>; mock it out
// so the component renders standalone.
jest.mock('reactflow', () => ({
  ...jest.requireActual('reactflow'),
  Handle: () => null,
}));

const base: NetworkNodeData = {
  nodeType: NODE_TYPES.NETWORK,
  networkId: 'cudn/net-a',
  name: 'net-a',
  kind: 'CUDN',
  typeLabel: 'LocalNet',
  topologyKind: 'localnet',
  management: 'managed',
  provisioned: true,
  vmCount: 0,
  isUplink: false,
  state: 'ready',
  rollupState: 'ready',
  stateCounts: {},
  vlan: '120',
  subnetName: 'net-a-sn',
  subnetSource: 'managed',
  cidr: '10.0.1.0/24',
  gatewayName: '',
};

// A vsrx-north network: not set up by this tool; its subnet is found through its VMs.
const vsrxNorth: NetworkNodeData = {
  ...base,
  networkId: 'cudn/vsrx-north',
  name: 'vsrx-north',
  management: 'not-managed',
  provisioned: false,
  vmCount: 2,
  state: 'na',
  rollupState: 'na',
  vlan: '190',
  subnetName: 'vsrx-north-sn',
  subnetSource: 'seen-through-vms',
  cidr: '10.20.30.0/24',
};

const layer2: NetworkNodeData = {
  ...base,
  networkId: 'cudn/l2',
  name: 'l2',
  typeLabel: 'Layer 2',
  topologyKind: 'layer2',
  management: 'layer2',
  provisioned: false,
  vlan: '',
  subnetName: '',
  subnetSource: '',
  cidr: '192.168.10.0/24',
  gatewayName: 'gw-a',
};

const pod: NetworkNodeData = {
  ...base,
  networkId: 'pod-network',
  name: 'Cluster pod network',
  kind: 'Pod',
  typeLabel: 'Pod',
  topologyKind: 'layer2',
  management: 'pod',
  provisioned: false,
  vlan: '',
  subnetName: '',
  subnetSource: '',
  cidr: undefined,
  rollupState: 'na',
};

const renderNode = (data: NetworkNodeData) =>
  render(<NetworkNode {...({ data, selected: false } as any)} />);

const MANAGEMENT_WORDS = /Managed by this tool|Managed \(adopted subnet\)|Not managed by this tool/;

describe('NetworkNode LocalNet', () => {
  it('shows vsrx-north as a LocalNet with its VLAN and the VPC subnet seen through its VMs, and no health dot', () => {
    renderNode(vsrxNorth);
    expect(screen.getByText('LocalNet')).toBeInTheDocument();
    expect(screen.getByText('VLAN 190 · VPC subnet vsrx-north-sn')).toBeInTheDocument();
    expect(screen.getByText('10.20.30.0/24 · seen through VM interfaces')).toBeInTheDocument();
    expect(screen.getByText('Not managed by this tool')).toBeInTheDocument();
    expect(screen.getByText('2 VMs')).toBeInTheDocument();
    expect(screen.queryByTestId('network-health-dot')).not.toBeInTheDocument();
  });

  it('says several VPC subnets', () => {
    renderNode({ ...vsrxNorth, subnetSource: 'several', subnetName: '', cidr: undefined });
    expect(screen.getByText('VLAN 190')).toBeInTheDocument();
    expect(screen.getByText('several VPC subnets')).toBeInTheDocument();
  });

  it('says the VPC subnet was not found', () => {
    renderNode({ ...vsrxNorth, subnetSource: 'not-found', subnetName: '', cidr: undefined });
    expect(screen.getByText('VPC subnet not found')).toBeInTheDocument();
  });

  it('says the VPC subnet is unknown when the network has no VMs', () => {
    renderNode({ ...vsrxNorth, subnetSource: 'no-vms', subnetName: '', cidr: undefined, vmCount: 0 });
    expect(screen.getByText('VPC subnet unknown: no VMs on this network')).toBeInTheDocument();
  });

  it('shows the subnet this tool manages and its address range', () => {
    renderNode(base);
    expect(screen.getByText('VLAN 120 · VPC subnet net-a-sn')).toBeInTheDocument();
    expect(screen.getByText('10.0.1.0/24')).toBeInTheDocument();
    expect(screen.getByText('Managed by this tool')).toBeInTheDocument();
    expect(screen.getByTestId('network-health-dot')).toBeInTheDocument();
  });

  it('shows subnet pending for a managed network with no subnet yet, whatever the source says', () => {
    renderNode({ ...base, provisioned: false, subnetName: '', subnetSource: 'not-found', cidr: undefined });
    expect(screen.getByText('subnet pending')).toBeInTheDocument();
    expect(screen.queryByText('VPC subnet not found')).not.toBeInTheDocument();
  });

  it('shows subnet pending for a managed network with an empty source', () => {
    renderNode({ ...base, provisioned: false, subnetName: '', subnetSource: '', cidr: undefined });
    expect(screen.getByText('subnet pending')).toBeInTheDocument();
  });

  it('labels an adopted-subnet network', () => {
    renderNode({ ...base, management: 'managed-adopted' });
    expect(screen.getByText('Managed (adopted subnet)')).toBeInTheDocument();
    expect(screen.getByTestId('network-health-dot')).toBeInTheDocument();
  });

  it('says no VLAN when the network has none', () => {
    renderNode({ ...base, vlan: '' });
    expect(screen.getByText('no VLAN · VPC subnet net-a-sn')).toBeInTheDocument();
  });

  it('gives the health dot a title and an aria-label with the state', () => {
    renderNode({ ...base, rollupState: 'attention' });
    const dot = screen.getByTestId('network-health-dot');
    expect(dot).toHaveAttribute('title', 'Blocked');
    expect(dot).toHaveAttribute('aria-label', 'Health: Blocked');
  });
});

describe('NetworkNode Layer 2', () => {
  it('shows no VPC side, its address range and its gateway, with no management words', () => {
    renderNode(layer2);
    expect(screen.getByText('Layer 2')).toBeInTheDocument();
    expect(screen.getByText('No VPC side')).toBeInTheDocument();
    expect(screen.getByText('192.168.10.0/24')).toBeInTheDocument();
    expect(screen.getByText('gateway gw-a')).toBeInTheDocument();
    expect(screen.queryByText(MANAGEMENT_WORDS)).not.toBeInTheDocument();
  });

  it('shows no management words for a Layer 2 network, even one marked managed', () => {
    renderNode({ ...layer2, management: 'managed' });
    expect(screen.queryByText(MANAGEMENT_WORDS)).not.toBeInTheDocument();
  });

  it('says no gateway when none serves it', () => {
    renderNode({ ...layer2, gatewayName: '', cidr: undefined });
    expect(screen.getByText('no gateway')).toBeInTheDocument();
  });
});

describe('NetworkNode cluster pod network', () => {
  it('says traffic leaves through the cluster network and is not checked', () => {
    renderNode({ ...pod, vmCount: 3 });
    expect(screen.getByText('Pod')).toBeInTheDocument();
    expect(
      screen.getByText("Traffic leaves through the cluster's own network. This tool does not check it."),
    ).toBeInTheDocument();
    expect(screen.queryByText(MANAGEMENT_WORDS)).not.toBeInTheDocument();
    expect(screen.getByText('3 VMs')).toBeInTheDocument();
  });
});

describe('NetworkNode badge', () => {
  it.each([base, vsrxNorth, layer2, pod])('never shows the resource type CUDN (%#)', (data) => {
    renderNode(data);
    expect(screen.queryByText('CUDN')).not.toBeInTheDocument();
  });
});

describe('NetworkNode DNS and DHCP badges', () => {
  it('shows DHCP on and DNS off from the serving gateway', () => {
    renderNode({ ...layer2, services: { dhcp: 'on', dns: 'off' } });
    expect(screen.getByTestId('network-badge-dhcp')).toHaveTextContent('DHCP on');
    expect(screen.getByTestId('network-badge-dns')).toHaveTextContent('DNS off');
  });

  it('shows no DNS or DHCP badge when no gateway serves the network', () => {
    renderNode(layer2);
    expect(screen.queryByTestId('network-badge-dhcp')).not.toBeInTheDocument();
    expect(screen.queryByTestId('network-badge-dns')).not.toBeInTheDocument();
  });
});
