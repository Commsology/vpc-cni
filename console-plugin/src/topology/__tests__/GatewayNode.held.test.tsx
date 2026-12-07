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
  state: 'na',
};

const props = (data: GatewayData) => ({ data, selected: false } as unknown as React.ComponentProps<typeof GatewayNode>);

describe('GatewayNode held by a Standby site', () => {
  it('is greyed and badged while held', () => {
    const { container } = render(<GatewayNode {...props({ ...base, held: 'PilotLight' })} />);
    expect(screen.getByText('Held (PilotLight)')).toBeInTheDocument();
    expect((container.firstChild as HTMLElement).style.opacity).toBe('0.55');
  });

  it('is drawn as usual when live', () => {
    const { container } = render(<GatewayNode {...props(base)} />);
    expect(screen.queryByText(/^Held/)).toBeNull();
    expect((container.firstChild as HTMLElement).style.opacity).not.toBe('0.55');
  });
});
