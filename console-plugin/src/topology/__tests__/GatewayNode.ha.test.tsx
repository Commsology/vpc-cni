import React from 'react';
import { render, screen } from '@testing-library/react';
import '@testing-library/jest-dom';
import GatewayNode from '../components/GatewayNode';
import { NODE_TYPES, GatewayData } from '../types';

jest.mock('reactflow', () => ({
  ...jest.requireActual('reactflow'),
  Handle: () => null,
}));

const base: GatewayData = {
  nodeType: NODE_TYPES.GATEWAY,
  name: 'gw',
  namespace: 'ns',
  mode: 'Gateway',
  networks: [],
  connectedSubnetIds: [],
  state: 'ready',
};

// NodeProps has many required fields the component does not read.
const props = (data: GatewayData) => ({ data, selected: false } as unknown as React.ComponentProps<typeof GatewayNode>);

describe('GatewayNode high availability', () => {
  it('draws one pod row per member and marks the active one', () => {
    render(
      <GatewayNode
        {...props({
          ...base,
          ha: {
            activeMember: 1,
            standbyReady: true,
            members: [
              { index: 0, nodeName: 'worker-a', role: 'Standby', ready: true },
              { index: 1, nodeName: 'worker-b', role: 'Active', ready: true },
            ],
          },
        })}
      />,
    );
    const rows = screen.getAllByTestId('gateway-pod');
    expect(rows).toHaveLength(2);
    expect(rows[1]).toHaveTextContent('Active');
    expect(rows[1]).toHaveTextContent('worker-b');
    expect(rows[1]).toHaveAttribute('data-carries-traffic', 'true');
    expect(rows[0]).toHaveAttribute('data-carries-traffic', 'false');
  });

  it('shows "No standby" when the standby is not ready', () => {
    render(<GatewayNode {...props({ ...base, ha: { activeMember: 0, standbyReady: false, members: [{ index: 0, nodeName: 'worker-a', role: 'Active', ready: true }] } })} />);
    expect(screen.getByText('No standby')).toBeInTheDocument();
  });

  it('draws no pod rows when HA is off', () => {
    render(<GatewayNode {...props(base)} />);
    expect(screen.queryAllByTestId('gateway-pod')).toHaveLength(0);
  });
});
