import React from 'react';
import { render, screen } from '@testing-library/react';
import { act } from '@testing-library/react';
import TopTalkersSection, { cloudLogsLine } from '../TopTalkersSection';
import { apiClient } from '../../api/client';

jest.mock('../../api/client', () => ({ apiClient: { flowsTop: jest.fn(), flowsStatus: jest.fn() } }));
const flowsTop = apiClient.flowsTop as jest.Mock;
const flowsStatus = apiClient.flowsStatus as jest.Mock;

const status = (cloudLogs: Record<string, unknown>, bytesPerDay = 0) => ({
  data: { cloudLogs: { enabled: false, lastSend: '', lastError: '', lastErrorText: '', queued: 0, dropped: 0, ...cloudLogs }, bytesPerDay, historyFrom: '', agents: [] },
});

beforeEach(() => {
  flowsTop.mockReset(); flowsStatus.mockReset();
  flowsTop.mockResolvedValue({ data: { talkers: [
    { key: { a: '10.0.0.1', b: '10.0.0.2', servicePort: 443, proto: 6 }, aVM: { namespace: 'app', name: 'web', network: 'app/l2' }, bVM: null, bytes: 1_200_000, packets: 900, conns: 4, server: '10.0.0.2' },
  ], gaps: [], historyFrom: '2026-10-22T00:00:00Z', repairedHours: [] } });
});

// The text of each cell of each body row, in order.
const cells = () => screen.getAllByRole('row').slice(1).map((r) => Array.from(r.querySelectorAll('td')).map((c) => c.textContent));

describe('TopTalkersSection', () => {
  it('puts the end that owns the service port under To', async () => {
    flowsStatus.mockResolvedValue(status({}));
    flowsTop.mockResolvedValue({ data: { talkers: [
      { key: { a: '10.0.0.1', b: '10.0.0.2', servicePort: 22, proto: 6 }, aVM: null, bVM: null, bytes: 10, packets: 1, conns: 1, server: '10.0.0.1' },
    ], gaps: [], historyFrom: '', repairedHours: [] } });
    render(<TopTalkersSection />);
    await screen.findByText('TCP 22');
    expect(cells()[0].slice(0, 2)).toEqual(['10.0.0.2', '10.0.0.1']);
    expect(screen.getByText('Connections (summed per minute)')).toBeInTheDocument();
  });
  it('keeps ICMP ends in address order and labels them End A and End B', async () => {
    flowsStatus.mockResolvedValue(status({}));
    flowsTop.mockResolvedValue({ data: { talkers: [
      { key: { a: '10.0.0.1', b: '10.0.0.2', servicePort: 0, proto: 1 }, aVM: null, bVM: null, bytes: 10, packets: 1, conns: 0, server: '' },
    ], gaps: [], historyFrom: '', repairedHours: [] } });
    render(<TopTalkersSection />);
    await screen.findByText('ICMP');
    expect(cells()[0].slice(0, 2)).toEqual(['End A: 10.0.0.1', 'End B: 10.0.0.2']);
  });
  it('gives the Cloud Logs volume in MB below 1 GB', () => {
    const on = { enabled: true, lastSend: '', lastError: '', lastErrorText: '', queued: 0, dropped: 0 };
    expect(cloudLogsLine(on, 450_000_000)).toBe('Cloud Logs: on, last sent never, about 450 MB a day');
    expect(cloudLogsLine(on, 2_000_000_000)).toBe('Cloud Logs: on, last sent never, about 2.0 GB a day');
  });
  it('warns when flow history could not be saved, and refreshes the status with the live poll', async () => {
    jest.useFakeTimers();
    flowsStatus.mockResolvedValue({ data: { ...status({}).data, storeError: 'disk full' } });
    render(<TopTalkersSection />);
    await act(async () => { await Promise.resolve(); });
    expect(screen.getByText('Flow history could not be saved completely. Some traffic may be missing.')).toBeInTheDocument();
    await act(async () => { jest.advanceTimersByTime(30_000); });
    expect(flowsStatus).toHaveBeenCalledTimes(2);
    jest.useRealTimers();
  });
  it('shows the Cloud Logs line when on', async () => {
    flowsStatus.mockResolvedValue(status({ enabled: true, lastSend: '2026-10-29T10:00:00Z' }, 2_000_000_000));
    render(<TopTalkersSection />);
    expect(await screen.findByText('Cloud Logs: on, last sent 2026-10-29 11:00 CET, about 2.0 GB a day')).toBeInTheDocument();
  });
  it('shows Cloud Logs off', async () => {
    flowsStatus.mockResolvedValue(status({ enabled: false }));
    render(<TopTalkersSection />);
    expect(await screen.findByText('Cloud Logs: off')).toBeInTheDocument();
  });
  it('shows dropped batches and the last error', async () => {
    flowsStatus.mockResolvedValue(status({ enabled: true, dropped: 3, lastError: '2026-10-29T09:00:00Z', lastErrorText: 'rejected' }));
    render(<TopTalkersSection />);
    expect(await screen.findByText(/3 batches were dropped/)).toBeInTheDocument();
    expect(screen.getByText(/rejected/)).toBeInTheDocument();
  });
  it('lists talkers with sizes and protocol', async () => {
    flowsStatus.mockResolvedValue(status({}));
    render(<TopTalkersSection />);
    expect(await screen.findByText('1.2 MB')).toBeInTheDocument();
    expect(screen.getByText('TCP 443')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'app/web' })).toBeInTheDocument();
  });
  it('shows the off message', async () => {
    flowsTop.mockResolvedValue({ error: { code: 'FLOW_MONITORING_OFF', message: 'x', status: 404 } });
    flowsStatus.mockResolvedValue({ error: { code: 'FLOW_MONITORING_OFF', message: 'x', status: 404 } });
    render(<TopTalkersSection />);
    expect(await screen.findByText(/Flow monitoring is not switched on\./)).toBeInTheDocument();
    expect(screen.queryByText(/Cloud Logs/)).not.toBeInTheDocument();
  });
});
