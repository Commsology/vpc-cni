import React from 'react';
import { render, screen, fireEvent, waitFor, within, act } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter } from 'react-router-dom-v5-compat';
import { VMPathView } from '../VMPathView';
import { apiClient } from '../../../api/client';
import { Hop, InterfacePath, VMPath } from '../../../api/topologyPath';

jest.mock('../../../api/client', () => ({
  apiClient: { getVMPath: jest.fn(), traceflow: jest.fn() },
}));

const getVMPath = apiClient.getVMPath as jest.Mock;

const hop = (over: Partial<Hop>): Hop => ({ kind: 'network', name: 'hop', state: 'ok', reason: '', link: '', ...over });

const iface = (over: Partial<InterfacePath> = {}): InterfacePath => ({
  interface: 'net0',
  networkKey: 'cudn/net-a',
  networkName: 'net-a',
  networkKind: 'ClusterUserDefinedNetwork',
  management: 'managed',
  outbound: [
    hop({ kind: 'vm', name: 'vsrx', state: 'ok', reason: 'running with 10.0.0.5' }),
    hop({ kind: 'network', name: 'net-a', state: 'ok', reason: 'subnet ready', link: '/vpc-networking/networks' }),
    hop({ kind: 'exit', name: 'exit', state: 'broken', reason: 'no way out' }),
    hop({ kind: 'internet', name: 'Internet', state: 'not-checked', reason: 'stops here' }),
  ],
  inbound: [hop({ kind: 'internet', name: 'Internet', state: 'none', reason: 'no inbound path' })],
  inboundEntries: [{ via: '149.81.1.1', protocol: 'tcp', port: '443', state: 'ok', reason: 'admitted' }],
  state: 'broken',
  ...over,
});

const path = (over: Partial<VMPath> = {}): VMPath => ({
  namespace: 'vsrx-test',
  name: 'vsrx',
  state: 'broken',
  summary: 'Outbound broken at hop 3: no way out.',
  interfaces: [iface()],
  ...over,
});

const renderView = (onBack = jest.fn()) =>
  render(
    <MemoryRouter>
      <VMPathView namespace="vsrx-test" name="vsrx" onBack={onBack} />
    </MemoryRouter>,
  );

beforeEach(() => {
  jest.clearAllMocks();
  getVMPath.mockResolvedValue({ data: path() });
});

describe('VMPathView', () => {
  it('shows the summary, then Outbound and Inbound lists in hop order', async () => {
    renderView();
    expect(await screen.findByText('Outbound broken at hop 3: no way out.')).toBeInTheDocument();
    const outbound = screen.getByRole('list', { name: 'Outbound net0' });
    const rows = within(outbound).getAllByRole('listitem');
    expect(rows.map((r) => within(r).getByTestId('hop-name').textContent)).toEqual(['vsrx', 'net-a', 'exit', 'Internet']);
    expect(screen.getByRole('list', { name: 'Inbound net0' })).toBeInTheDocument();
    expect(getVMPath).toHaveBeenCalledWith('vsrx-test', 'vsrx', false);
  });

  it('labels every state with text and colours only broken rows as danger', async () => {
    renderView();
    const outbound = await screen.findByRole('list', { name: 'Outbound net0' });
    const rows = within(outbound).getAllByRole('listitem');
    expect(within(rows[0]).getByText('OK')).toBeInTheDocument();
    expect(within(rows[2]).getByText('Blocked')).toBeInTheDocument();
    expect(within(rows[3]).getByText('Not checked')).toBeInTheDocument();
    const inbound = screen.getByRole('list', { name: 'Inbound net0' });
    expect(within(inbound).getByText('None')).toBeInTheDocument();
    expect(within(rows[2]).getByText('no way out')).toBeInTheDocument();
    expect(rows.map((r) => r.getAttribute('data-danger'))).toEqual([null, null, 'true', null]);
    expect(within(inbound).getAllByRole('listitem')[0]).not.toHaveAttribute('data-danger');
  });

  it('shows a warning hop as an amber Warning, not as blocked', async () => {
    getVMPath.mockResolvedValue({
      data: path({
        state: 'warning',
        interfaces: [
          iface({
            outbound: [hop({ kind: 'exit', name: 'exit', state: 'warning', reason: 'no way out: no floating IP and no public gateway' })],
            state: 'warning',
          }),
        ],
      }),
    });
    renderView();
    const outbound = await screen.findByRole('list', { name: 'Outbound net0' });
    const row = within(outbound).getAllByRole('listitem')[0];
    const badge = within(row).getByText('Warning');
    expect(badge.closest('.pf-v5-c-label')).toHaveClass('pf-m-gold');
    expect(row).toHaveAttribute('data-warning', 'true');
    expect(row).not.toHaveAttribute('data-danger');
    expect(screen.queryByText(/Broken/)).toBeNull();
  });

  it('lists load balancer hops, a failing member as Blocked', async () => {
    getVMPath.mockResolvedValue({
      data: path({
        interfaces: [
          iface({
            loadBalancers: [
              hop({ kind: 'load-balancer', name: 'web', state: 'broken', reason: 'listener 443, member failing its health check', link: '/vpc-networking/load-balancers/web?namespace=vsrx-test' }),
            ],
          }),
        ],
      }),
    });
    renderView();
    const list = await screen.findByRole('list', { name: 'Load balancers net0' });
    const row = within(list).getByRole('listitem');
    expect(within(row).getByText('web')).toBeInTheDocument();
    expect(within(row).getByText('Blocked')).toBeInTheDocument();
    expect(within(row).getByText('listener 443, member failing its health check')).toBeInTheDocument();
  });

  it('shows no load balancer section when there is none', async () => {
    renderView();
    await screen.findByRole('list', { name: 'Outbound net0' });
    expect(screen.queryByRole('list', { name: 'Load balancers net0' })).toBeNull();
  });

  it('renders inbound entries as a table of via, protocol, port, state and reason', async () => {
    renderView();
    const table = await screen.findByRole('grid', { name: 'Inbound entries net0' });
    const headers = within(table).getAllByRole('columnheader').map((h) => h.textContent);
    expect(headers).toEqual(['Via', 'Protocol', 'Port', 'State', 'Reason']);
    const cells = within(table).getAllByRole('cell').map((c) => c.textContent);
    expect(cells).toEqual(['149.81.1.1', 'tcp', '443', 'OK', 'admitted']);
  });

  it('renders a link only for hops that have one', async () => {
    renderView();
    const link = await screen.findByRole('link', { name: 'net-a' });
    expect(link).toHaveAttribute('href', '/vpc-networking/networks');
    expect(screen.getAllByRole('link')).toHaveLength(1);
  });

  it('shows two gateway paths for one interface, each labelled by its gateway', async () => {
    const gw = (name: string) =>
      iface({ outbound: [hop({ kind: 'gateway', name, state: 'not-checked', reason: 'more than one gateway' })], inbound: [], inboundEntries: [] });
    getVMPath.mockResolvedValue({ data: path({ interfaces: [gw('gw-a'), gw('gw-b')] }) });
    renderView();
    expect(await screen.findByText('net0 via gateway gw-a')).toBeInTheDocument();
    expect(screen.getByText('net0 via gateway gw-b')).toBeInTheDocument();
  });

  it('shows the VPC data time and the unavailable warning', async () => {
    getVMPath.mockResolvedValue({ data: path({ vpcError: 'boom', vpcFetchedAt: '2026-10-17T10:20:30Z' }) });
    renderView();
    expect(await screen.findByText('VPC data is unavailable; VPC checks are marked not checked.')).toBeInTheDocument();
    expect(screen.getByText(/^VPC data as of \d\d:\d\d:\d\d$/)).toBeInTheDocument();
  });

  it('Refresh fetches again with refresh=true', async () => {
    renderView();
    await screen.findByText('Outbound broken at hop 3: no way out.');
    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }));
    await waitFor(() => expect(getVMPath).toHaveBeenLastCalledWith('vsrx-test', 'vsrx', true));
  });

  it('Back to map calls onBack', async () => {
    const onBack = jest.fn();
    renderView(onBack);
    await screen.findByText('Outbound broken at hop 3: no way out.');
    fireEvent.click(screen.getByRole('button', { name: 'Back to map' }));
    expect(onBack).toHaveBeenCalled();
  });

  it('shows VM not found with Back to map on a 404', async () => {
    getVMPath.mockResolvedValue({ error: { code: 'NOT_FOUND', message: 'VM not found' } });
    renderView();
    expect(await screen.findByText('VM not found')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Back to map' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument();
  });

  it('shows an error with Retry on any other failure', async () => {
    getVMPath.mockResolvedValueOnce({ error: { code: 'HTTP_ERROR', message: 'HTTP 500' } });
    renderView();
    expect(await screen.findByText('HTTP 500')).toBeInTheDocument();
    getVMPath.mockResolvedValue({ data: path() });
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
    expect(await screen.findByText('Outbound broken at hop 3: no way out.')).toBeInTheDocument();
  });

  it('renders a link only for a console path, never for // or a full URL', async () => {
    const outbound = ['//evil.example/x', '/\\evil.example/x', 'https://evil.example/x', 'networks'].map((link, i) =>
      hop({ name: `h${i}`, link }),
    );
    getVMPath.mockResolvedValue({ data: path({ interfaces: [iface({ outbound })] }) });
    renderView();
    expect(await screen.findByText('h0')).toBeInTheDocument();
    expect(screen.queryAllByRole('link')).toHaveLength(0);
  });

  it('labels the cluster pod network interface and names hops that have no name', async () => {
    const podIface = iface({
      interface: 'default',
      networkKey: '',
      networkName: '',
      networkKind: '',
      management: '',
      outbound: [hop({ kind: 'pod-network', name: '', state: 'not-checked', reason: 'cluster pod network: traffic leaves through the cluster\'s own routing' })],
      inbound: [],
      inboundEntries: [],
    });
    const internalIface = iface({
      interface: 'net1',
      networkName: 'l2-a',
      outbound: [hop({ kind: 'internal', name: '', state: 'none', reason: 'internal only: no gateway serves this network' })],
      inbound: [],
      inboundEntries: [],
    });
    getVMPath.mockResolvedValue({ data: path({ interfaces: [podIface, internalIface] }) });
    renderView();
    expect(await screen.findByText('Network: cluster pod network')).toBeInTheDocument();
    expect(screen.getByText('Network: l2-a')).toBeInTheDocument();
    const podHop = within(screen.getByRole('list', { name: 'Outbound default' })).getByTestId('hop-name');
    expect(podHop.textContent).toBe('cluster pod network');
    const internalHop = within(screen.getByRole('list', { name: 'Outbound net1' })).getByTestId('hop-name');
    expect(internalHop.textContent).toBe('internal');
  });

  it('refreshes itself every 30 seconds from the cache, and stops on unmount', async () => {
    jest.useFakeTimers();
    try {
      const view = renderView();
      await act(async () => { await jest.advanceTimersByTimeAsync(0); });
      expect(getVMPath).toHaveBeenCalledTimes(1);
      await act(async () => { await jest.advanceTimersByTimeAsync(30000); });
      expect(getVMPath).toHaveBeenCalledTimes(2);
      expect(getVMPath).toHaveBeenLastCalledWith('vsrx-test', 'vsrx', false);
      view.unmount();
      expect(jest.getTimerCount()).toBe(0);
      await act(async () => { await jest.advanceTimersByTimeAsync(90000); });
      expect(getVMPath).toHaveBeenCalledTimes(2);
    } finally {
      jest.useRealTimers();
    }
  });

  it('while VPC data loads, shows an info line and asks again after 2 seconds, then polls every 30', async () => {
    jest.useFakeTimers();
    try {
      getVMPath.mockResolvedValueOnce({ data: path({ vpcPending: true }) }).mockResolvedValue({ data: path() });
      const view = renderView();
      await act(async () => { await jest.advanceTimersByTimeAsync(0); });
      expect(screen.getByText('Loading VPC data…')).toBeInTheDocument();
      expect(screen.queryByText(/VPC data is unavailable/)).not.toBeInTheDocument();
      expect(getVMPath).toHaveBeenCalledTimes(1);

      await act(async () => { await jest.advanceTimersByTimeAsync(2000); });
      expect(getVMPath).toHaveBeenCalledTimes(2);
      expect(getVMPath).toHaveBeenLastCalledWith('vsrx-test', 'vsrx', false);
      expect(screen.queryByText('Loading VPC data…')).not.toBeInTheDocument();

      await act(async () => { await jest.advanceTimersByTimeAsync(25000); });
      expect(getVMPath).toHaveBeenCalledTimes(2);
      await act(async () => { await jest.advanceTimersByTimeAsync(3000); });
      expect(getVMPath).toHaveBeenCalledTimes(3);
      view.unmount();
      expect(jest.getTimerCount()).toBe(0);
    } finally {
      jest.useRealTimers();
    }
  });

  it('clears a pending retry on unmount', async () => {
    jest.useFakeTimers();
    try {
      getVMPath.mockResolvedValue({ data: path({ vpcPending: true }) });
      const view = renderView();
      await act(async () => { await jest.advanceTimersByTimeAsync(0); });
      view.unmount();
      expect(jest.getTimerCount()).toBe(0);
      await act(async () => { await jest.advanceTimersByTimeAsync(10000); });
      expect(getVMPath).toHaveBeenCalledTimes(1);
    } finally {
      jest.useRealTimers();
    }
  });

  it('drops a slow answer for the old VM after the VM changes', async () => {
    let resolveOld: (v: unknown) => void = () => undefined;
    getVMPath.mockImplementation((ns: string, name: string) =>
      name === 'x'
        ? new Promise((r) => { resolveOld = r; })
        : Promise.resolve({ data: path({ namespace: ns, name, summary: 'summary for y' }) }),
    );
    const view = render(
      <MemoryRouter>
        <VMPathView namespace="a" name="x" onBack={jest.fn()} />
      </MemoryRouter>,
    );
    view.rerender(
      <MemoryRouter>
        <VMPathView namespace="b" name="y" onBack={jest.fn()} />
      </MemoryRouter>,
    );
    expect(await screen.findByText('summary for y')).toBeInTheDocument();
    await act(async () => {
      resolveOld({ data: path({ namespace: 'a', name: 'x', summary: 'summary for x' }) });
    });
    expect(screen.queryByText('summary for x')).not.toBeInTheDocument();
    expect(screen.getByText('summary for y')).toBeInTheDocument();
  });

  it('Trace opens the trace form with this VM and its only interface as the source', async () => {
    renderView();
    fireEvent.click(await screen.findByRole('button', { name: 'Trace' }));
    expect(screen.getByLabelText('Source')).toHaveValue('vsrx-test/vsrx/net0');
  });
});
