import React from 'react';
import { render, screen, within } from '@testing-library/react';
import '@testing-library/jest-dom';
import VMNode from '../components/VMNode';
import { NODE_TYPES, VMNodeData } from '../types';

jest.mock('reactflow', () => ({
  ...jest.requireActual('reactflow'),
  Handle: () => null,
}));

// The T7 VM: out through the gateway's floating IP, port 8080 blocked on the way in.
const t7: VMNodeData = {
  nodeType: NODE_TYPES.VM,
  name: 't7-vm',
  namespace: 'e2e-t7',
  stopped: false,
  state: 'attention',
  stateWord: 'Blocked',
  out: { state: 'ready', text: 'gateway floating IP 203.0.113.41' },
  in: { state: 'attention', text: 'tcp 8080 blocked: gateway security group +1 more' },
};

const renderNode = (data: VMNodeData) => render(<VMNode {...({ data, selected: false } as any)} />);

describe('VMNode', () => {
  it('VMNode shows VM tag, state word and both lines', () => {
    const { container } = renderNode(t7);
    expect(screen.getByText('VM')).toBeInTheDocument();
    expect(container.querySelector('svg')).toBeTruthy(); // the VM icon
    expect(screen.getByText('t7-vm')).toBeInTheDocument();
    expect(screen.getByText('e2e-t7')).toBeInTheDocument();
    expect(screen.getByText('Blocked')).toBeInTheDocument();
    const out = screen.getByTestId('vm-line-out');
    expect(within(out).getByText('Out')).toBeInTheDocument();
    expect(within(out).getByText('gateway floating IP 203.0.113.41')).toBeInTheDocument();
    const inLine = screen.getByTestId('vm-line-in');
    expect(within(inLine).getByText('In')).toBeInTheDocument();
    expect(within(inLine).getByText('tcp 8080 blocked: gateway security group +1 more')).toBeInTheDocument();
    expect(within(out).getByTestId('vm-line-dot')).toHaveAttribute('title', 'OK');
    expect(within(inLine).getByTestId('vm-line-dot')).toHaveAttribute('title', 'Blocked');
    expect(screen.getByTestId('vm-state-dot')).toHaveAttribute('title', 'Blocked');
  });

  it('VMNode shows no state dot for a VM with no path', () => {
    renderNode({ ...t7, state: 'none', stateWord: 'OK' });
    expect(screen.queryByTestId('vm-state-dot')).not.toBeInTheDocument();
  });

  it('VMNode starting VM says Starting with a dot', () => {
    renderNode({ ...t7, state: 'na', stateWord: 'Starting', out: { state: 'na', text: 'starting' }, in: { state: 'na', text: 'starting' } });
    expect(screen.getByText('Starting')).toBeInTheDocument();
    expect(screen.getByTestId('vm-state-dot')).toHaveAttribute('title', 'Not checked');
  });

  it('VMNode VM in CrashLoopBackOff says Blocked with a red dot at full opacity', () => {
    const { container } = renderNode({ ...t7, out: { state: 'attention', text: 'VM is not running: CrashLoopBackOff' } });
    expect(screen.getByText('Blocked')).toBeInTheDocument();
    expect(screen.getByTestId('vm-state-dot')).toHaveStyle({ backgroundColor: '#c9190b' });
    expect(container.firstChild).toHaveStyle({ opacity: '1' });
  });

  it('VMNode dims only a stopped VM', () => {
    const { container } = renderNode({ ...t7, stopped: true, state: 'none', stateWord: 'Stopped' });
    expect(container.firstChild).toHaveStyle({ opacity: '0.7' });
  });

  it('VMNode shows no MAC', () => {
    const { container } = renderNode(t7);
    expect(container.textContent).not.toMatch(/([0-9a-f]{2}:){5}[0-9a-f]{2}/i);
  });

  it('VMNode truncates long lines with a tooltip', () => {
    const long = 'no way out: no floating IP and the subnet has no public gateway, and more words to overflow the card';
    renderNode({ ...t7, out: { state: 'warning', text: long } });
    const text = screen.getByText(long);
    expect(text).toHaveAttribute('title', long);
    expect(text).toHaveStyle({ overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' });
  });

  it('VMNode stopped VM says Stopped and has no dot on its lines', () => {
    renderNode({
      ...t7,
      stopped: true,
      state: 'none',
      stateWord: 'Stopped',
      out: { state: 'none', text: 'stopped' },
      in: { state: 'none', text: 'stopped' },
    });
    expect(screen.getByText('Stopped')).toBeInTheDocument();
    expect(screen.queryAllByTestId('vm-line-dot')).toHaveLength(0);
    expect(screen.queryByTestId('vm-state-dot')).not.toBeInTheDocument();
    expect(screen.getAllByText('stopped')).toHaveLength(2);
  });
});
