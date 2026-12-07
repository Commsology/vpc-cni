import React from 'react';
import { render, screen } from '@testing-library/react';
import '@testing-library/jest-dom';
import SubnetNode from '../components/SubnetNode';
import { NODE_TYPES, SubnetNodeData } from '../types';

// React Flow's <Handle> requires a zustand store from <ReactFlow>; mock it out
// so the component renders standalone.
jest.mock('reactflow', () => ({
  ...jest.requireActual('reactflow'),
  Handle: () => null,
}));

const base: SubnetNodeData = {
  nodeType: NODE_TYPES.SUBNET,
  subnetModelId: 'subnet/sn1',
  name: 'demo2-subnet',
  cidr: '10.240.64.0/24',
  rollupState: 'ready',
};

const renderNode = (data: SubnetNodeData) =>
  render(<SubnetNode {...({ data, selected: false } as any)} />);

describe('SubnetNode', () => {
  it('renders the CIDR', () => {
    renderNode(base);
    expect(screen.getByText('10.240.64.0/24')).toBeInTheDocument();
  });

  it('names the network ACL on the card', () => {
    renderNode({ ...base, networkAclName: 'acl-lan' });
    expect(screen.getByText(/ACL acl-lan/)).toBeInTheDocument();
  });

  it('shows the PGW badge when a public gateway is attached', () => {
    renderNode({ ...base, publicGatewayId: 'pgw-1', publicGatewayName: 'pgw-fra' });
    expect(screen.getByText(/PGW/)).toBeInTheDocument();
  });

  it('shows "no PGW" when the VPC data says none is attached', () => {
    renderNode({ ...base, publicGatewayId: '' });
    expect(screen.getByText(/no PGW/i)).toBeInTheDocument();
  });

  it('shows neither marker when PGW state is unknown (VPC data unavailable)', () => {
    renderNode(base);
    expect(screen.queryByText(/PGW/)).toBeNull();
  });
});
