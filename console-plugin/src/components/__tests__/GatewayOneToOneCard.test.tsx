import React from 'react';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react';
import '@testing-library/jest-dom';
import GatewayOneToOneCard from '../GatewayOneToOneCard';
import { NetworkGateway } from '../../api/types';

const gw = (over: Partial<NetworkGateway> = {}): NetworkGateway => ({
  name: 'gw',
  namespace: 'ns',
  phase: 'Ready',
  mode: 'Gateway',
  networks: [],
  uplink: { network: 'up', publicAddressRange: { enabled: true, prefixLength: 29 } },
  publicAddressRangeCIDR: '163.1.2.8/29',
  nat: { oneToOne: [{ externalAddress: '163.1.2.10', internalAddress: '10.1.0.20' }] },
  firewall: { enabled: true, rules: [{ name: 'https' }] },
  ...over,
});

const fill = (ext: string, vm: string) => {
  fireEvent.change(screen.getByLabelText('Public address'), { target: { value: ext } });
  fireEvent.change(screen.getByLabelText('VM address'), { target: { value: vm } });
};

describe('GatewayOneToOneCard', () => {
  it('renders nothing for a gateway without a public address range', () => {
    const { container } = render(<GatewayOneToOneCard gateway={gw({ uplink: { network: 'up' }, publicAddressRangeCIDR: undefined })} onSave={jest.fn()} />);
    expect(container).toBeEmptyDOMElement();
  });

  it('renders nothing for a router without an uplink', () => {
    const { container } = render(<GatewayOneToOneCard gateway={gw({ uplink: undefined, publicAddressRangeCIDR: undefined })} onSave={jest.fn()} />);
    expect(container).toBeEmptyDOMElement();
  });

  it('shows the range and each mapping', () => {
    render(<GatewayOneToOneCard gateway={gw()} onSave={jest.fn()} />);
    expect(screen.getByText('163.1.2.8/29')).toBeInTheDocument();
    expect(screen.getByText('163.1.2.10')).toBeInTheDocument();
    expect(screen.getByText('10.1.0.20')).toBeInTheDocument();
  });

  it('says so when there are no mappings', () => {
    render(<GatewayOneToOneCard gateway={gw({ nat: {} })} onSave={jest.fn()} />);
    expect(screen.getByText(/No VM has its own public address/i)).toBeInTheDocument();
  });

  it('adds a mapping only after the confirm, keeping the existing ones', async () => {
    const onSave = jest.fn().mockResolvedValue(undefined);
    render(<GatewayOneToOneCard gateway={gw()} onSave={onSave} />);
    fill('163.1.2.11', '10.1.0.21');
    fireEvent.click(screen.getByRole('button', { name: 'Add mapping' }));
    expect(onSave).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }));
    await waitFor(() =>
      expect(onSave).toHaveBeenCalledWith([
        { externalAddress: '163.1.2.10', internalAddress: '10.1.0.20' },
        { externalAddress: '163.1.2.11', internalAddress: '10.1.0.21' },
      ]),
    );
  });

  it('keeps Add disabled for an address that is not IPv4 or is already used', () => {
    render(<GatewayOneToOneCard gateway={gw()} onSave={jest.fn()} />);
    const add = screen.getByRole('button', { name: 'Add mapping' });
    expect(add).toBeDisabled();
    fill('163.1.2', '10.1.0.21');
    expect(add).toBeDisabled();
    fill('163.1.2.10', '10.1.0.21'); // public address already mapped
    expect(add).toBeDisabled();
    fill('163.1.2.11', '10.1.0.20'); // VM already mapped
    expect(add).toBeDisabled();
    fill('163.1.2.11', '10.1.0.21');
    expect(add).toBeEnabled();
  });

  it('removes a mapping after the confirm', async () => {
    const onSave = jest.fn().mockResolvedValue(undefined);
    render(<GatewayOneToOneCard gateway={gw()} onSave={onSave} />);
    fireEvent.click(screen.getByRole('button', { name: 'Remove 163.1.2.10' }));
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }));
    await waitFor(() => expect(onSave).toHaveBeenCalledWith([]));
  });

  it('does nothing when the confirm is cancelled', () => {
    const onSave = jest.fn();
    render(<GatewayOneToOneCard gateway={gw()} onSave={onSave} />);
    fireEvent.click(screen.getByRole('button', { name: 'Remove 163.1.2.10' }));
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(onSave).not.toHaveBeenCalled();
  });

  it('tells a high availability gateway that the pods are rebuilt one at a time', () => {
    render(<GatewayOneToOneCard gateway={gw({ highAvailabilityEnabled: true })} onSave={jest.fn()} />);
    fireEvent.click(screen.getByRole('button', { name: 'Remove 163.1.2.10' }));
    const dialog = screen.getByRole('dialog');
    expect(within(dialog).getByText(/one at a time/i)).toBeInTheDocument();
  });

  it('tells a single-pod gateway that traffic stops briefly', () => {
    render(<GatewayOneToOneCard gateway={gw({ highAvailabilityEnabled: false })} onSave={jest.fn()} />);
    fireEvent.click(screen.getByRole('button', { name: 'Remove 163.1.2.10' }));
    const dialog = screen.getByRole('dialog');
    expect(within(dialog).getByText(/traffic through this gateway stops briefly/i)).toBeInTheDocument();
  });

  it('warns that a mapping opens every port when the gateway has no firewall rules', () => {
    render(<GatewayOneToOneCard gateway={gw({ firewall: undefined })} onSave={jest.fn()} />);
    expect(screen.getByText(/no firewall rules/i)).toBeInTheDocument();
  });

  it('does not warn when the firewall has rules', () => {
    render(<GatewayOneToOneCard gateway={gw()} onSave={jest.fn()} />);
    expect(screen.queryByText(/no firewall rules/i)).not.toBeInTheDocument();
  });

  it('shows the operator\'s refusal of a mapping', () => {
    const g = gw({ conditions: [{ type: 'Ready', status: 'False', message: 'member 0: ensure pod: nat.oneToOne[0]: externalAddress 1.2.3.4 is not inside the public address range 163.1.2.8/29' }] });
    render(<GatewayOneToOneCard gateway={g} onSave={jest.fn()} />);
    expect(screen.getByText(/is not inside the public address range/)).toBeInTheDocument();
  });

  it('shows the error when the save is refused', async () => {
    const onSave = jest.fn().mockRejectedValue(new Error('this gateway has no public address range'));
    render(<GatewayOneToOneCard gateway={gw()} onSave={onSave} />);
    fireEvent.click(screen.getByRole('button', { name: 'Remove 163.1.2.10' }));
    fireEvent.click(screen.getByRole('button', { name: 'Confirm' }));
    expect(await screen.findByText('this gateway has no public address range')).toBeInTheDocument();
  });
});
