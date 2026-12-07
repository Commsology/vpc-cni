import React from 'react';
import { render, screen, act, fireEvent } from '@testing-library/react';
import VMTrafficSection from '../VMTrafficSection';
import { apiClient } from '../../api/client';

jest.mock('../../api/client', () => ({ apiClient: { flowsVM: jest.fn(), flowsStatus: jest.fn() } }));
const flowsVM = apiClient.flowsVM as jest.Mock;
const flowsStatus = apiClient.flowsStatus as jest.Mock;
const statusOk = (over: Record<string, unknown> = {}) => ({
  data: { cloudLogs: { enabled: false, lastSend: '', lastError: '', lastErrorText: '', queued: 0, dropped: 0 }, bytesPerDay: 0, historyFrom: '', agents: [], ...over },
});

const vm = { namespace: 'app', name: 'web', network: 'app/l2' };
const row = (over: Record<string, unknown>) => ({
  minute: '2026-10-29T10:00:00Z', vm, peer: '10.0.0.9', peerVM: null, servicePort: 443, proto: 6,
  initiator: 'vm', bytesOut: 10, bytesIn: 10, packetsOut: 1, packetsIn: 1, conns: 1, node: 'w1', ...over,
});
const ok = (over: Record<string, unknown> = {}) => ({
  data: { rows: [], gaps: [], historyFrom: '2026-10-22T00:00:00Z', repairedHours: [], window: { from: '2026-10-29T09:55:00Z', to: '2026-10-29T10:00:00Z' }, ...over },
});

beforeEach(() => {
  flowsVM.mockReset(); flowsVM.mockResolvedValue(ok());
  flowsStatus.mockReset(); flowsStatus.mockResolvedValue(statusOk());
});
afterEach(() => { jest.useRealTimers(); });

describe('VMTrafficSection', () => {
  it('sorts rows by total bytes, biggest first', async () => {
    flowsVM.mockResolvedValue(ok({ rows: [
      row({ peer: '10.0.0.1', bytesOut: 5, bytesIn: 5 }),
      row({ peer: '10.0.0.2', bytesOut: 5000, bytesIn: 5000 }),
      row({ peer: '10.0.0.3', bytesOut: 100, bytesIn: 100 }),
    ] }));
    render(<VMTrafficSection namespace="app" name="web" />);
    await screen.findByText('10.0.0.2');
    const peers = screen.getAllByTestId('flow-peer').map((e) => e.textContent);
    expect(peers).toEqual(['10.0.0.2', '10.0.0.3', '10.0.0.1']);
  });

  it('names the firewall rule that decides a flow, and says when the default denies', async () => {
    flowsVM.mockResolvedValue(ok({ rows: [
      row({ peer: '10.0.0.1', bytesOut: 9, firewall: { rule: 'app/web-to-db', allowed: true } }),
      row({ peer: '10.0.0.2', bytesOut: 8, firewall: { rule: 'default deny', allowed: false } }),
      row({ peer: '10.0.0.3', bytesOut: 7 }),
    ] }));
    render(<VMTrafficSection namespace="app" name="web" />);
    await screen.findByText('10.0.0.1');
    const cells = screen.getAllByTestId('flow-rule').map((e) => e.textContent);
    expect(cells).toEqual(['Allowed by app/web-to-db', 'Denied by default deny', '\u2014']);
  });

  it('says a rule is not enforced instead of calling the traffic denied', async () => {
    flowsVM.mockResolvedValue(ok({ rows: [
      row({ peer: '10.0.0.1', bytesOut: 9, firewall: { rule: 'app/block-8081', allowed: true, notEnforced: true, reason: 'multi-network policy is off' } }),
    ] }));
    render(<VMTrafficSection namespace="app" name="web" />);
    await screen.findByText('10.0.0.1');
    expect(screen.getByTestId('flow-rule').textContent).toBe('Not enforced: app/block-8081');
  });

  it('says a default deny is not enforced instead of calling the traffic denied', async () => {
    flowsVM.mockResolvedValue(ok({ rows: [
      row({ peer: '10.0.0.2', bytesOut: 8, firewall: { rule: 'default deny', allowed: true, notEnforced: true, reason: 'multi-network policy is off' } }),
    ] }));
    render(<VMTrafficSection namespace="app" name="web" />);
    await screen.findByText('10.0.0.2');
    expect(screen.getByTestId('flow-rule').textContent).toBe('Not enforced: default deny');
  });

  it('links the peer when it is a VM', async () => {
    flowsVM.mockResolvedValue(ok({ rows: [row({ peerVM: { namespace: 'db', name: 'pg', network: 'db/l2' } })] }));
    render(<VMTrafficSection namespace="app" name="web" />);
    const link = await screen.findByRole('link', { name: 'db/pg' });
    expect(link).toHaveAttribute('href', '/k8s/ns/db/kubevirt.io~v1~VirtualMachine/pg');
  });

  it('links a peer made by a VPCVirtualMachine to its Networked VMs page', async () => {
    flowsVM.mockResolvedValue(ok({ rows: [row({ peerVM: { namespace: 'db', name: 'pg', network: 'db/l2', vvm: true } })] }));
    render(<VMTrafficSection namespace="app" name="web" />);
    const link = await screen.findByRole('link', { name: 'db/pg' });
    expect(link).toHaveAttribute('href', '/vpc-networking/networked-vms/db/pg');
  });

  it('says which networks have no known address, and never calls them quiet', async () => {
    flowsVM.mockResolvedValue(ok({ unknownAddressNetworks: ['app/l2'] }));
    render(<VMTrafficSection namespace="app" name="web" />);
    expect(await screen.findByText('This VM reports no address on network app/l2, so its traffic on that network cannot be shown.')).toBeInTheDocument();
    expect(screen.queryByText(/No traffic recorded/)).not.toBeInTheDocument();
  });

  it('shows bytes and packets each way, the interface as a detail, and how connections are counted', async () => {
    flowsVM.mockResolvedValue(ok({ rows: [row({ bytesOut: 1_200_000, packetsOut: 900, bytesIn: 3000, packetsIn: 7, iface: 'ens1f0' })] }));
    render(<VMTrafficSection namespace="app" name="web" />);
    expect(await screen.findByText('1.2 MB, 900 packets')).toBeInTheDocument();
    expect(screen.getByText('3 KB, 7 packets')).toBeInTheDocument();
    expect(screen.getByText('Connections (summed per minute)')).toBeInTheDocument();
    expect(screen.getByTestId('flow-peer').closest('tr')).toHaveAttribute('title', 'Seen on interface ens1f0');
  });

  it('clears the old rows when the window changes', async () => {
    flowsVM.mockResolvedValueOnce(ok({ rows: [row({ peer: '10.1.1.1' })] }));
    flowsVM.mockImplementation(() => new Promise(() => undefined));
    render(<VMTrafficSection namespace="app" name="web" />);
    await screen.findByText('10.1.1.1');
    fireEvent.click(screen.getByRole('button', { name: 'Last hour' }));
    expect(screen.queryByText('10.1.1.1')).not.toBeInTheDocument();
  });

  it('shows a window too large to answer', async () => {
    flowsVM.mockResolvedValue({ error: { code: 'WINDOW_TOO_LARGE', message: 'This window is too large to answer quickly. Choose a shorter one.', status: 504 } });
    render(<VMTrafficSection namespace="app" name="web" />);
    expect(await screen.findByText('This window is too large to answer quickly. Choose a shorter one.')).toBeInTheDocument();
  });

  it('warns when flow history could not be saved', async () => {
    flowsStatus.mockResolvedValue(statusOk({ storeDropped: 3 }));
    render(<VMTrafficSection namespace="app" name="web" />);
    expect(await screen.findByText('Flow history could not be saved completely. Some traffic may be missing.')).toBeInTheDocument();
  });

  it('warns when a recorder could not keep up, or a VM address is inside the internal ranges', async () => {
    flowsStatus.mockResolvedValue(statusOk({ agentDroppedFlows: { w1: 0, w2: 12 }, vmAddressInInternalRanges: ['app/web 172.23.0.5'] }));
    render(<VMTrafficSection namespace="app" name="web" />);
    expect(await screen.findByText('The recorder on w2 could not keep up and missed some connections.')).toBeInTheDocument();
    expect(screen.queryByText(/The recorder on w1/)).not.toBeInTheDocument();
    expect(screen.getByText('VM app/web has the address 172.23.0.5, inside the cluster\'s internal ranges, so its traffic with other internal addresses is not recorded.')).toBeInTheDocument();
  });

  it('warns when the dropped-flow count of a recorder could not be read', async () => {
    flowsStatus.mockResolvedValue(statusOk({ agentMetricsErrors: { w3: 'the agent\'s metrics port answered 503' } }));
    render(<VMTrafficSection namespace="app" name="web" />);
    expect(await screen.findByText('The recorder on w3 could not be checked for missed connections: the agent\'s metrics port answered 503')).toBeInTheDocument();
  });

  it('says when the status cannot be read, but not when flow monitoring is off', async () => {
    flowsStatus.mockResolvedValue({ error: { code: 'COLLECTOR_UNAVAILABLE', message: 'x', status: 503 } });
    const { unmount } = render(<VMTrafficSection namespace="app" name="web" />);
    expect(await screen.findByText('Flow monitoring status could not be read.')).toBeInTheDocument();
    unmount();
    flowsVM.mockResolvedValue({ error: { code: 'FLOW_MONITORING_OFF', message: 'x', status: 404 } });
    flowsStatus.mockResolvedValue({ error: { code: 'FLOW_MONITORING_OFF', message: 'x', status: 404 } });
    render(<VMTrafficSection namespace="app" name="web" />);
    await screen.findByText(/not switched on/);
    expect(screen.queryByText('Flow monitoring status could not be read.')).not.toBeInTheDocument();
  });

  it('refreshes the status with the live poll', async () => {
    jest.useFakeTimers();
    render(<VMTrafficSection namespace="app" name="web" />);
    await act(async () => { await Promise.resolve(); });
    expect(flowsStatus).toHaveBeenCalledTimes(1);
    await act(async () => { jest.advanceTimersByTime(30_000); });
    expect(flowsStatus).toHaveBeenCalledTimes(2);
  });

  it('shows one banner line per gap', async () => {
    flowsVM.mockResolvedValue(ok({ gaps: [
      { node: 'w1', from: '2026-10-29T09:00:00Z', to: '2026-10-29T09:30:00Z', reason: 'agent not ready' },
      { node: 'w2', from: '2026-10-29T09:10:00Z', to: '2026-10-29T09:20:00Z', reason: 'no agent' },
    ] }));
    render(<VMTrafficSection namespace="app" name="web" />);
    expect(await screen.findByText('No flow data from w1 from 10:00 CET to 10:30 CET. Traffic in that time is not shown.')).toBeInTheDocument();
    expect(screen.getByText('Reason: the recorder was not running')).toBeInTheDocument();
    expect(screen.getByText('No flow data from w2 from 10:10 CET to 10:20 CET. Traffic in that time is not shown.')).toBeInTheDocument();
    expect(screen.getByText('Reason: no recorder on this worker')).toBeInTheDocument();
  });

  it('says when history starts later than asked, and when records were damaged', async () => {
    flowsVM.mockResolvedValue(ok({
      historyFrom: '2026-10-29T09:58:00Z',
      repairedHours: ['2026-10-29T08:00:00Z'],
    }));
    render(<VMTrafficSection namespace="app" name="web" />);
    expect(await screen.findByText('History starts at 2026-10-29 10:58 CET.')).toBeInTheDocument();
    expect(screen.getByText('Some records from 2026-10-29 09:00 CET were damaged and are missing.')).toBeInTheDocument();
  });

  it('polls every 30 seconds in live mode', async () => {
    jest.useFakeTimers();
    render(<VMTrafficSection namespace="app" name="web" />);
    await act(async () => { await Promise.resolve(); });
    expect(flowsVM).toHaveBeenCalledTimes(1);
    expect(flowsVM.mock.calls[0][2]).toEqual({ kind: 'live' });
    await act(async () => { jest.advanceTimersByTime(30_000); });
    expect(flowsVM).toHaveBeenCalledTimes(2);
    await act(async () => { jest.advanceTimersByTime(30_000); });
    expect(flowsVM).toHaveBeenCalledTimes(3);
  });

  it('does not poll in a fixed window', async () => {
    jest.useFakeTimers();
    render(<VMTrafficSection namespace="app" name="web" />);
    await act(async () => { await Promise.resolve(); });
    fireEvent.click(screen.getByRole('button', { name: 'Last hour' }));
    await act(async () => { await Promise.resolve(); });
    const n = flowsVM.mock.calls.length;
    expect(flowsVM.mock.calls[n - 1][2].kind).toBe('range');
    await act(async () => { jest.advanceTimersByTime(90_000); });
    expect(flowsVM).toHaveBeenCalledTimes(n);
  });

  it('shows the off message on FLOW_MONITORING_OFF', async () => {
    flowsVM.mockResolvedValue({ error: { code: 'FLOW_MONITORING_OFF', message: 'x', status: 404 } });
    render(<VMTrafficSection namespace="app" name="web" />);
    expect(await screen.findByText('Flow monitoring is not switched on. An admin can turn it on with the chart value flowMonitoring.enabled.')).toBeInTheDocument();
  });

  it('shows other errors as errors, not as the off message', async () => {
    flowsVM.mockResolvedValue({ error: { code: 'NOT_FOUND', message: 'nope', status: 404 } });
    render(<VMTrafficSection namespace="app" name="web" />);
    expect(await screen.findByText('nope')).toBeInTheDocument();
    expect(screen.queryByText(/not switched on/)).not.toBeInTheDocument();
  });

  it('puts dates in gap lines for windows longer than 24 hours', async () => {
    flowsVM.mockResolvedValue(ok({
      window: { from: '2026-10-22T10:00:00Z', to: '2026-10-29T10:00:00Z' },
      gaps: [{ node: 'w1', from: '2026-10-28T09:00:00Z', to: '2026-10-28T09:30:00Z', reason: 'agent sends nothing' }],
    }));
    render(<VMTrafficSection namespace="app" name="web" />);
    expect(await screen.findByText('No flow data from w1 from 2026-10-28 10:00 CET to 2026-10-28 10:30 CET. Traffic in that time is not shown.')).toBeInTheDocument();
    expect(screen.getByText('Reason: the recorder sent nothing')).toBeInTheDocument();
  });

  it('ignores a late live response after the window changes', async () => {
    let resolveLive: (v: unknown) => void = () => undefined;
    flowsVM.mockImplementationOnce(() => new Promise((r) => { resolveLive = r; }));
    flowsVM.mockResolvedValue(ok({ rows: [row({ peer: '10.9.9.9' })] }));
    render(<VMTrafficSection namespace="app" name="web" />);
    fireEvent.click(screen.getByRole('button', { name: 'Last hour' }));
    await screen.findByText('10.9.9.9');
    await act(async () => { resolveLive(ok({ rows: [row({ peer: '10.1.1.1' })] })); });
    expect(screen.queryByText('10.1.1.1')).not.toBeInTheDocument();
    expect(screen.getByText('10.9.9.9')).toBeInTheDocument();
  });

  it('stops polling on unmount', async () => {
    jest.useFakeTimers();
    const { unmount } = render(<VMTrafficSection namespace="app" name="web" />);
    await act(async () => { await Promise.resolve(); });
    unmount();
    await act(async () => { jest.advanceTimersByTime(90_000); });
    expect(flowsVM).toHaveBeenCalledTimes(1);
  });
});
