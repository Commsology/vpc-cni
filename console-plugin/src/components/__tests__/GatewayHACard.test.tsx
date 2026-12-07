import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import '@testing-library/jest-dom';
import GatewayHACard from '../GatewayHACard';
import { NetworkGateway } from '../../api/types';

const gw = (over: Partial<NetworkGateway> = {}): NetworkGateway => ({
  name: 'gw',
  namespace: 'ns',
  phase: 'Ready',
  mode: 'Gateway',
  networks: [],
  highAvailabilityEnabled: true,
  highAvailability: {
    activeMember: 1,
    standbyReady: true,
    lastFailoverTime: '2026-10-20T10:00:00Z',
    lastFailoverReason: 'NodeLost',
    lastFailoverSeconds: 7,
    members: [
      { index: 0, nodeName: 'worker-a', role: 'Standby', ready: true },
      { index: 1, nodeName: 'worker-b', role: 'Active', ready: true },
    ],
  },
  ...over,
});

describe('GatewayHACard', () => {
  it('renders nothing when the gateway does not use HA', () => {
    const { container } = render(<GatewayHACard gateway={gw({ highAvailabilityEnabled: false, highAvailability: undefined })} onSwitch={jest.fn()} />);
    expect(container).toBeEmptyDOMElement();
  });

  it('shows the active and the standby node', () => {
    render(<GatewayHACard gateway={gw()} onSwitch={jest.fn()} />);
    expect(screen.getByText('Active on worker-b')).toBeInTheDocument();
    expect(screen.getByText('Standby on worker-a')).toBeInTheDocument();
  });

  it('shows the last failover with its reason and duration', () => {
    render(<GatewayHACard gateway={gw()} onSwitch={jest.fn()} />);
    expect(screen.getByText(/NodeLost/)).toBeInTheDocument();
    expect(screen.getByText(/7 s/)).toBeInTheDocument();
  });

  it('warns "No standby" when HA is on and the standby is not ready', () => {
    const base = gw();
    render(<GatewayHACard gateway={gw({ highAvailability: { ...base.highAvailability!, standbyReady: false } })} onSwitch={jest.fn()} />);
    expect(screen.getByText('No standby')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Switch active' })).toBeDisabled();
  });

  it('does not warn when the standby is ready', () => {
    render(<GatewayHACard gateway={gw()} onSwitch={jest.fn()} />);
    expect(screen.queryByText('No standby')).not.toBeInTheDocument();
  });

  it('asks for confirmation and switches only after the confirm', async () => {
    const onSwitch = jest.fn().mockResolvedValue(undefined);
    render(<GatewayHACard gateway={gw()} onSwitch={onSwitch} />);
    fireEvent.click(screen.getByRole('button', { name: 'Switch active' }));
    expect(onSwitch).not.toHaveBeenCalled();
    expect(screen.getByText(/briefly interrupt/i)).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Confirm switch' }));
    await waitFor(() => expect(onSwitch).toHaveBeenCalledTimes(1));
  });

  it('does not switch when the dialog is cancelled', () => {
    const onSwitch = jest.fn();
    render(<GatewayHACard gateway={gw()} onSwitch={onSwitch} />);
    fireEvent.click(screen.getByRole('button', { name: 'Switch active' }));
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(onSwitch).not.toHaveBeenCalled();
  });

  it('shows the error when the switch is refused', async () => {
    const onSwitch = jest.fn().mockRejectedValue(new Error('the standby is not ready'));
    render(<GatewayHACard gateway={gw()} onSwitch={onSwitch} />);
    fireEvent.click(screen.getByRole('button', { name: 'Switch active' }));
    fireEvent.click(screen.getByRole('button', { name: 'Confirm switch' }));
    expect(await screen.findByText('the standby is not ready')).toBeInTheDocument();
  });
});
