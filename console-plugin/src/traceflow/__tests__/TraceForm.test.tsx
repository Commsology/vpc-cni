import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import TraceForm from '../TraceForm';
import { apiClient } from '../../api/client';

jest.mock('../../api/client', () => ({ apiClient: { traceflow: jest.fn(), traceProbeEnabled: jest.fn().mockResolvedValue(false) } }));

const traceflow = apiClient.traceflow as jest.Mock;

describe('TraceForm', () => {
  beforeEach(() => {
    traceflow.mockReset();
    traceflow.mockResolvedValue({ data: { verdict: 'allowed', path: 'p', hops: [], firstBlock: -1, vpcDataAt: '2026-10-27T12:00:00Z' } });
  });

  it('fills protocol and port from a preset', () => {
    render(<TraceForm />);
    fireEvent.click(screen.getByRole('button', { name: 'SSH (22)' }));
    expect(screen.getByLabelText('Protocol')).toHaveValue('tcp');
    expect(screen.getByLabelText('Port')).toHaveValue(22);
  });

  it('turns the port off for ping', () => {
    render(<TraceForm />);
    fireEvent.click(screen.getByRole('button', { name: 'Ping' }));
    expect(screen.getByLabelText('Protocol')).toHaveValue('icmp');
    expect(screen.getByLabelText('Port')).toBeDisabled();
  });

  it('preselects the only interface of the source VM', () => {
    render(<TraceForm source="app/web" interfaces={['nic1']} />);
    expect(screen.getByLabelText('Source')).toHaveValue('app/web/nic1');
  });

  it('sends the query and shows the answer', async () => {
    render(<TraceForm source="app/web" interfaces={['nic1']} />);
    fireEvent.change(screen.getByLabelText('Target'), { target: { value: '1.1.1.1' } });
    fireEvent.click(screen.getByRole('button', { name: 'Web (443)' }));
    fireEvent.click(screen.getByRole('button', { name: 'Trace' }));
    await waitFor(() => expect(traceflow).toHaveBeenCalledWith({ src: 'app/web/nic1', dst: '1.1.1.1', proto: 'tcp', port: 443 }));
    expect(await screen.findByText('Allowed')).toBeInTheDocument();
  });

  it('shows the server error', async () => {
    traceflow.mockResolvedValue({ error: { code: 'INVALID_TRACE', message: 'dst must be one address' } });
    render(<TraceForm source="app/web" />);
    fireEvent.change(screen.getByLabelText('Target'), { target: { value: 'x' } });
    fireEvent.click(screen.getByRole('button', { name: 'Trace' }));
    expect(await screen.findByText('dst must be one address')).toBeInTheDocument();
  });
});
