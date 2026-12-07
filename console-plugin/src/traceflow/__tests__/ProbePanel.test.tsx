import React from 'react';
import { render, screen, fireEvent, waitFor } from '@testing-library/react';
import ProbePanel from '../ProbePanel';
import { apiClient } from '../../api/client';
import { TraceQuery } from '../../api/types';

jest.mock('../../api/client', () => ({ apiClient: { traceProbeEnabled: jest.fn(), traceProbe: jest.fn() } }));

const enabled = apiClient.traceProbeEnabled as jest.Mock;
const probe = apiClient.traceProbe as jest.Mock;
const q: TraceQuery = { src: 'app/web/nic1', dst: '10.1.2.3', proto: 'tcp', port: 443 };

const answer = (over = {}) => ({
  data: {
    trace: { verdict: 'allowed', path: 'p', hops: [], firstBlock: -1, vpcDataAt: '2026-11-06T10:00:00Z' },
    probe: {
      sent: true, evidence: 'measured', from: 'vng-gw1', command: 'nc -z -w 3 10.1.2.3 443', outcome: 'reached',
      detail: 'the TCP connection was made', scopeVerdict: 'allowed', agreement: 'agrees',
      explanation: 'the rules allow it and the packet got through', note: 'One packet, sent from the gateway router pod.', at: '2026-11-06T10:00:01Z',
      ...over,
    },
  },
});

describe('ProbePanel', () => {
  beforeEach(() => {
    enabled.mockReset();
    probe.mockReset();
    enabled.mockResolvedValue(true);
    probe.mockResolvedValue(answer());
  });

  it('shows nothing when the feature is off', async () => {
    enabled.mockResolvedValue(false);
    render(<ProbePanel query={q} />);
    await waitFor(() => expect(enabled).toHaveBeenCalled());
    expect(screen.queryByRole('button', { name: /real test packet/i })).not.toBeInTheDocument();
  });

  it('asks for a confirmation before anything is sent', async () => {
    render(<ProbePanel query={q} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Send one real test packet' }));
    expect(probe).not.toHaveBeenCalled();
    expect(screen.getByText(/sends one real packet/i)).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(probe).not.toHaveBeenCalled();
  });

  it('sends once after the confirmation and shows the measured result', async () => {
    render(<ProbePanel query={q} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Send one real test packet' }));
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    await waitFor(() => expect(probe).toHaveBeenCalledTimes(1));
    expect(probe).toHaveBeenCalledWith(q);
    expect(await screen.findByText('Measured')).toBeInTheDocument();
    expect(screen.getByText('Agrees with the rules')).toBeInTheDocument();
    expect(screen.getByText(/the TCP connection was made/)).toBeInTheDocument();
    expect(screen.getByText(/gateway router pod/)).toBeInTheDocument();
  });

  it('says plainly when the packet and the rules differ', async () => {
    probe.mockResolvedValue(answer({ outcome: 'no-answer', agreement: 'differs', explanation: 'the rules allow it but the packet got no answer' }));
    render(<ProbePanel query={q} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Send one real test packet' }));
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    expect(await screen.findByText('Differs from the rules')).toBeInTheDocument();
  });

  it('explains when nothing was sent', async () => {
    probe.mockResolvedValue(answer({ sent: false, outcome: undefined, agreement: 'not-compared', explanation: 'no router on this path' }));
    render(<ProbePanel query={q} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Send one real test packet' }));
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    expect(await screen.findByText('No packet was sent')).toBeInTheDocument();
    expect(screen.getByText(/no router on this path/)).toBeInTheDocument();
  });

  it('shows the server error, including the rate limit', async () => {
    probe.mockResolvedValue({ error: { code: 'TRACE_PROBE_RATE_LIMITED', message: 'one real test packet every 5 seconds at most' } });
    render(<ProbePanel query={q} />);
    fireEvent.click(await screen.findByRole('button', { name: 'Send one real test packet' }));
    fireEvent.click(screen.getByRole('button', { name: 'Send' }));
    expect(await screen.findByText(/every 5 seconds at most/)).toBeInTheDocument();
  });

  it('does not send for UDP', async () => {
    render(<ProbePanel query={{ ...q, proto: 'udp' }} />);
    await waitFor(() => expect(enabled).toHaveBeenCalled());
    expect(screen.queryByRole('button', { name: 'Send one real test packet' })).not.toBeInTheDocument();
  });
});
