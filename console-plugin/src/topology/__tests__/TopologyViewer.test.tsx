import React from 'react';
import { render, screen, fireEvent, waitFor, act, within } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter, useLocation } from 'react-router-dom-v5-compat';
import { TopologyViewer } from '../TopologyViewer';
import { apiClient } from '../../api/client';
import { TopologyMap, MapNetwork, MapVM } from '../../api/topologyPath';

jest.mock('../../api/client', () => ({
  apiClient: {
    getVMPath: jest.fn(),
    getTopologyMap: jest.fn(),
    getNetworkGatewayMetricsSummary: jest.fn(),
    getSubnetMetrics: jest.fn(),
    listRoutingTables: jest.fn(),
    listRoutes: jest.fn(),
  },
}));

const mapNet = (name: string, over: Partial<MapNetwork> = {}): MapNetwork => ({
  key: `cudn/${name}`,
  name,
  namespace: '',
  kind: 'ClusterUserDefinedNetwork',
  topology: 'Localnet',
  management: 'managed',
  state: 'ok',
  subnetId: '',
  cidr: '',
  vlan: '',
  subnetName: '',
  subnetSource: '',
  gatewayName: '',
  ...over,
});

const mapVM = (name: string, key: string, over: Partial<MapVM> = {}): MapVM => ({
  namespace: 'ns',
  name,
  state: 'ok',
  running: true,
  interfaces: [{ name: 'net0', networkKey: key, ip: '10.0.0.10', mac: '02:00:00:00:00:01' }],
  out: { state: 'none', text: 'internal only' },
  in: { state: 'none', text: 'no inbound path' },
  ...over,
});

// net-a: 1 VM (inline), healthy. net-b: 7 VMs (grouped), one of them broken.
// net-bad: broken, 1 VM. net-c: not managed, 1 VM. One gateway uplinked on net-a.
const baseMap = (): TopologyMap => ({
  networks: [
    mapNet('net-a', { subnetId: 'sn-a' }),
    mapNet('net-b', { subnetId: 'sn-b' }),
    mapNet('net-bad', { subnetId: 'sn-bad', state: 'broken' }),
    mapNet('net-c', { management: 'not-managed', state: 'none' }),
    mapNet('l2', { topology: 'Layer2', management: 'layer2' }),
  ],
  vms: [
    mapVM('vm-a', 'cudn/net-a'),
    ...[0, 1, 2, 3, 4, 5, 6].map((i) => mapVM(`vm-b${i}`, 'cudn/net-b', i === 5 ? { state: 'broken' } : {})),
    mapVM('vm-bad', 'cudn/net-bad'),
    mapVM('vm-c', 'cudn/net-c'),
  ],
  subnets: ['sn-a', 'sn-b', 'sn-bad'].map((id) => ({ id, name: id, cidr: '10.0.0.0/24', publicGatewayName: 'pgw', networkAclName: 'acl' })),
  gateways: [{ namespace: 'gws', name: 'gw-a', state: 'ok', networkKeys: ['cudn/l2', 'cudn/net-a'], uplinkNetworkKey: 'cudn/net-a', floatingIp: '', parCidr: '' }],
  internet: { floatingIps: [], pars: [] },
});

const nodeEl = (container: HTMLElement, id: string) =>
  container.querySelector(`.react-flow__node[data-id="${id}"]`) as HTMLElement | null;

const LocationProbe: React.FC = () => <div data-testid="search">{useLocation().search}</div>;

const renderViewer = (url = '/vpc-networking/topology') =>
  render(
    <MemoryRouter initialEntries={[url]}>
      <TopologyViewer />
      <LocationProbe />
    </MemoryRouter>,
  );

const mapCalls = () => (apiClient.getTopologyMap as jest.Mock).mock.calls;

beforeEach(() => {
  jest.clearAllMocks();
  (apiClient.getTopologyMap as jest.Mock).mockResolvedValue({ data: baseMap() });
  (apiClient.getVMPath as jest.Mock).mockResolvedValue({
    data: { namespace: 'ns', name: 'vm-a', state: 'ok', summary: 'Path summary for vm-a.', interfaces: [] },
  });
  (apiClient.getNetworkGatewayMetricsSummary as jest.Mock).mockResolvedValue({ data: { metricsEnabled: false } });
  (apiClient.listRoutingTables as jest.Mock).mockResolvedValue({ data: [] });
  (apiClient.listRoutes as jest.Mock).mockResolvedValue({ data: [] });
});

describe('TopologyViewer interactions', () => {
  it('clicking a network node opens the detail drawer', async () => {
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'cudn/net-a')).toBeTruthy());
    fireEvent.click(nodeEl(container, 'cudn/net-a')!);
    expect(await screen.findByRole('heading', { level: 2, name: 'Network' })).toBeInTheDocument();
  });

  it('clicking a VM group toggles expansion and never opens the drawer', async () => {
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'group-cudn/net-b')).toBeTruthy());
    expect(nodeEl(container, 'vm/ns/vm-b0')).toBeNull();

    fireEvent.click(nodeEl(container, 'group-cudn/net-b')!);
    await waitFor(() => expect(nodeEl(container, 'vm/ns/vm-b0')).toBeTruthy());
    expect(screen.queryByRole('heading', { level: 2, name: 'Network' })).not.toBeInTheDocument();

    fireEvent.click(nodeEl(container, 'group-cudn/net-b')!);
    await waitFor(() => expect(nodeEl(container, 'vm/ns/vm-b0')).toBeNull());
  });

  it('clicking the pane clears the selection', async () => {
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'cudn/net-a')).toBeTruthy());
    fireEvent.click(nodeEl(container, 'cudn/net-a')!);
    await screen.findByRole('heading', { level: 2, name: 'Network' });

    fireEvent.click(container.querySelector('.react-flow__pane') as HTMLElement);
    await waitFor(() => expect(screen.queryByRole('heading', { level: 2, name: 'Network' })).not.toBeInTheDocument());
  });
});

describe('TopologyViewer Refresh', () => {
  it('renders a Refresh button, and clicking it asks the map endpoint for refresh=true', async () => {
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'cudn/net-a')).toBeTruthy());
    expect(mapCalls()).toEqual([[false]]);

    fireEvent.click(screen.getByRole('button', { name: 'Refresh' }));
    await waitFor(() => expect(mapCalls()).toHaveLength(2));
    expect(mapCalls()[1]).toEqual([true]);
  });
});

describe('TopologyViewer first draw', () => {
  it('calls no metrics or route endpoint before the first draw, nor after it', async () => {
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'cudn/net-a')).toBeTruthy());
    expect(apiClient.getNetworkGatewayMetricsSummary).not.toHaveBeenCalled();
    expect(apiClient.getSubnetMetrics).not.toHaveBeenCalled();
    expect(apiClient.listRoutingTables).not.toHaveBeenCalled();
    expect(apiClient.listRoutes).not.toHaveBeenCalled();
  });

  it("opening a gateway's drawer fetches its metrics", async () => {
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'gw/gws/gw-a')).toBeTruthy());
    fireEvent.click(nodeEl(container, 'gw/gws/gw-a')!);
    await waitFor(() => expect(apiClient.getNetworkGatewayMetricsSummary).toHaveBeenCalledWith('gw-a', 'gws'));
  });

  it("opening the VPC router's drawer fetches its routes", async () => {
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'vpc-router')).toBeTruthy());
    fireEvent.click(nodeEl(container, 'vpc-router')!);
    await waitFor(() => expect(apiClient.listRoutingTables).toHaveBeenCalled());
  });
});

describe('TopologyViewer drawer after switching gateway', () => {
  it('fetches metrics for the second gateway, not the first', async () => {
    const map = baseMap();
    map.gateways.push({ namespace: 'gws', name: 'gw-b', state: 'ok', networkKeys: ['cudn/l2'], uplinkNetworkKey: '', floatingIp: '', parCidr: '' });
    (apiClient.getTopologyMap as jest.Mock).mockResolvedValue({ data: map });
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'gw/gws/gw-b')).toBeTruthy());

    fireEvent.click(nodeEl(container, 'gw/gws/gw-a')!);
    await waitFor(() => expect(apiClient.getNetworkGatewayMetricsSummary).toHaveBeenCalledWith('gw-a', 'gws'));
    fireEvent.click(nodeEl(container, 'gw/gws/gw-b')!);
    await waitFor(() => expect(apiClient.getNetworkGatewayMetricsSummary).toHaveBeenLastCalledWith('gw-b', 'gws'));
  });
});

describe('TopologyViewer VPC data age', () => {
  it('shows when the VPC data was fetched', async () => {
    (apiClient.getTopologyMap as jest.Mock).mockResolvedValue({ data: { ...baseMap(), vpcFetchedAt: '2026-10-17T10:20:30Z' } });
    renderViewer();
    expect(await screen.findByText(/VPC data as of \d{2}:\d{2}:\d{2}/)).toBeInTheDocument();
  });

  it('warns without blocking when the VPC data is unavailable, and still draws the cluster', async () => {
    (apiClient.getTopologyMap as jest.Mock).mockResolvedValue({ data: { ...baseMap(), vpcError: 'VPC data unavailable' } });
    const { container } = renderViewer();
    expect(await screen.findByText('VPC data unavailable')).toBeInTheDocument();
    await waitFor(() => expect(nodeEl(container, 'cudn/net-a')).toBeTruthy());
    expect(nodeEl(container, 'vm/ns/vm-c')).toBeTruthy();
  });
});

describe('TopologyViewer while VPC data loads', () => {
  it('shows an info line, not a warning, and asks again after 2 seconds', async () => {
    jest.useFakeTimers();
    try {
      (apiClient.getTopologyMap as jest.Mock)
        .mockResolvedValueOnce({ data: { ...baseMap(), vpcPending: true } })
        .mockResolvedValue({ data: baseMap() });
      const { container } = renderViewer();
      await act(async () => { await jest.advanceTimersByTimeAsync(0); });
      expect(screen.getByText('Loading VPC data…')).toBeInTheDocument();
      expect(screen.queryByText('VPC data unavailable')).not.toBeInTheDocument();
      expect(nodeEl(container, 'cudn/net-a')).toBeTruthy();
      expect(mapCalls()).toHaveLength(1);

      await act(async () => { await jest.advanceTimersByTimeAsync(2000); });
      expect(mapCalls()).toHaveLength(2);
      expect(mapCalls()[1][0]).toBeFalsy();
      expect(screen.queryByText('Loading VPC data…')).not.toBeInTheDocument();
    } finally {
      jest.useRealTimers();
    }
  });
});

describe('TopologyViewer unmanaged networks', () => {
  it('labels a not-managed network and shows its VM', async () => {
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'cudn/net-c')).toBeTruthy());
    expect(nodeEl(container, 'cudn/net-c')!.textContent).toContain('Not managed');
    expect(nodeEl(container, 'vm/ns/vm-c')).toBeTruthy();
  });
});

describe('TopologyViewer focus on problems', () => {
  it('keeps only broken nodes and their VMs', async () => {
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'cudn/net-a')).toBeTruthy());

    fireEvent.click(screen.getByLabelText('Focus on problems'));

    await waitFor(() => expect(nodeEl(container, 'cudn/net-a')).toBeNull());
    expect(nodeEl(container, 'cudn/net-b')).toBeTruthy(); // owner of a broken VM
    expect(nodeEl(container, 'cudn/net-bad')).toBeTruthy(); // broken network
    expect(nodeEl(container, 'vm/ns/vm-bad')).toBeTruthy(); // its VM
    expect(nodeEl(container, 'vm/ns/vm-b5')).toBeTruthy(); // a broken VM, on a healthy network
    expect(nodeEl(container, 'vm/ns/vm-b0')).toBeNull(); // healthy VM, same network
    expect(nodeEl(container, 'cudn/net-c')).toBeNull(); // neutral network
    expect(nodeEl(container, 'vm/ns/vm-c')).toBeNull();
  });
});

describe('TopologyViewer focus on problems with a warning', () => {
  it('keeps a VM with a warning, even inside a group', async () => {
    const map = baseMap();
    map.vms = map.vms.map((v) => (v.name === 'vm-b2' ? { ...v, state: 'warning' } : v));
    (apiClient.getTopologyMap as jest.Mock).mockResolvedValue({ data: map });
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'cudn/net-a')).toBeTruthy());
    fireEvent.click(screen.getByLabelText('Focus on problems'));
    await waitFor(() => expect(nodeEl(container, 'vm/ns/vm-b2')).toBeTruthy());
    expect(nodeEl(container, 'vm/ns/vm-b0')).toBeNull();
  });
});

describe('TopologyViewer colour key and words', () => {
  it('shows a colour key in a corner of the map with the four states, no dot and what a VM colour means', async () => {
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'cudn/net-a')).toBeTruthy());
    const key = screen.getByTestId('colour-key');
    expect(container.querySelector('.react-flow')!.contains(key)).toBe(true);
    for (const word of ['OK', 'Blocked', 'Warning', 'Not checked']) {
      expect(within(key).getByText(word)).toBeInTheDocument();
    }
    expect(within(key).getAllByTestId('colour-key-dot')).toHaveLength(4);
    expect(within(key).getByText('no dot — no path (for example, a stopped VM)')).toBeInTheDocument();
    expect(within(key).getByText("A VM's colour is its worst step in or out.")).toBeInTheDocument();
    expect(screen.getAllByText("A VM's colour is its worst step in or out.")).toHaveLength(1);
  });

  it('never says Broken, even with a broken VM on the map', async () => {
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'vm/ns/vm-bad')).toBeTruthy());
    expect(screen.queryByText(/Broken/)).toBeNull();
    expect(container.innerHTML).not.toMatch(/Broken/);
  });
});

describe('TopologyViewer focus on problems with no problems', () => {
  it('shows "No problems found" instead of an empty canvas', async () => {
    const map = baseMap();
    map.networks = map.networks.filter((n) => n.state !== 'broken');
    map.vms = map.vms.filter((v) => v.state !== 'broken' && v.name !== 'vm-bad');
    (apiClient.getTopologyMap as jest.Mock).mockResolvedValue({ data: map });
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'cudn/net-a')).toBeTruthy());
    fireEvent.click(screen.getByLabelText('Focus on problems'));
    expect(await screen.findByText('No problems found')).toBeInTheDocument();
    expect(screen.getByText(/blocked/)).toBeInTheDocument();
  });
});

describe('TopologyViewer errors', () => {
  it('shows the BFF message when the first load fails', async () => {
    (apiClient.getTopologyMap as jest.Mock).mockResolvedValue({ error: { code: 'INTERNAL', message: 'internal error' } });
    renderViewer();
    expect(await screen.findByText('internal error')).toBeInTheDocument();
  });
});

describe('TopologyViewer VM path view', () => {
  it('clicking a VM node sets ?vm= and shows the path view; Back to map clears it', async () => {
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'vm/ns/vm-a')).toBeTruthy());
    fireEvent.click(nodeEl(container, 'vm/ns/vm-a')!);
    expect(await screen.findByText('Path summary for vm-a.')).toBeInTheDocument();
    expect(screen.getByTestId('search').textContent).toBe('?vm=ns%2Fvm-a');
    expect(apiClient.getVMPath).toHaveBeenCalledWith('ns', 'vm-a', false);

    fireEvent.click(screen.getByRole('button', { name: 'Back to map' }));
    await waitFor(() => expect(screen.getByTestId('search').textContent).toBe(''));
    await waitFor(() => expect(nodeEl(container, 'vm/ns/vm-a')).toBeTruthy());
    expect(screen.queryByText('Path summary for vm-a.')).not.toBeInTheDocument();
  });

  it('opens the path view directly from ?vm=<ns>/<name>', async () => {
    renderViewer('/vpc-networking/topology?vm=ns/vm-a');
    expect(await screen.findByText('Path summary for vm-a.')).toBeInTheDocument();
  });

  it('Enter on a query that matches exactly one VM opens its path view', async () => {
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'vm/ns/vm-a')).toBeTruthy());
    const input = screen.getByPlaceholderText('Search name, IP, MAC');
    fireEvent.change(input, { target: { value: 'vm-bad' } });
    fireEvent.keyDown(input, { key: 'Enter' });
    await waitFor(() => expect(screen.getByTestId('search').textContent).toBe('?vm=ns%2Fvm-bad'));
  });

  it('Enter does nothing when the query matches several VMs', async () => {
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'vm/ns/vm-a')).toBeTruthy());
    const input = screen.getByPlaceholderText('Search name, IP, MAC');
    fireEvent.change(input, { target: { value: 'vm-b' } });
    fireEvent.keyDown(input, { key: 'Enter' });
    expect(screen.getByTestId('search').textContent).toBe('');
  });

  it.each(['foo', 'ns/', '/name', 'a/b/c'])('a malformed ?vm=%s draws the map with a notice and keeps polling', async (value) => {
    const { container } = renderViewer(`/vpc-networking/topology?vm=${value}`);
    await waitFor(() => expect(nodeEl(container, 'cudn/net-a')).toBeTruthy());
    expect(screen.getByText('Ignored ?vm= value: expected namespace/name')).toBeInTheDocument();
    expect(apiClient.getVMPath).not.toHaveBeenCalled();
    expect(mapCalls()).toHaveLength(1);
  });

  it('Enter opens the exact name match even when the name is the start of another VM name', async () => {
    const map = baseMap();
    map.vms.push(mapVM('vm-b', 'cudn/net-a', { interfaces: [] }));
    (apiClient.getTopologyMap as jest.Mock).mockResolvedValue({ data: map });
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'vm/ns/vm-a')).toBeTruthy());
    const input = screen.getByPlaceholderText('Search name, IP, MAC');
    fireEvent.change(input, { target: { value: 'vm-b' } });
    fireEvent.keyDown(input, { key: 'Enter' });
    await waitFor(() => expect(screen.getByTestId('search').textContent).toBe('?vm=ns%2Fvm-b'));
  });

  it('Enter opens the exact ns/name match', async () => {
    const map = baseMap();
    map.vms.push(mapVM('vm-b', 'cudn/net-a', { namespace: 'other', interfaces: [] }));
    map.vms.push(mapVM('vm-b2', 'cudn/net-a', { namespace: 'other', interfaces: [] }));
    (apiClient.getTopologyMap as jest.Mock).mockResolvedValue({ data: map });
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'vm/ns/vm-a')).toBeTruthy());
    const input = screen.getByPlaceholderText('Search name, IP, MAC');
    fireEvent.change(input, { target: { value: 'other/vm-b' } });
    fireEvent.keyDown(input, { key: 'Enter' });
    await waitFor(() => expect(screen.getByTestId('search').textContent).toBe('?vm=other%2Fvm-b'));
  });

  it('Enter opens the exact IP match when that IP is the start of another IP', async () => {
    const map = baseMap();
    map.vms = [
      mapVM('one', 'cudn/net-a', { interfaces: [{ name: 'net0', networkKey: 'cudn/net-a', ip: '10.0.0.1', mac: '02:00:00:00:00:11' }] }),
      mapVM('ten', 'cudn/net-a', { interfaces: [{ name: 'net0', networkKey: 'cudn/net-a', ip: '10.0.0.10', mac: '02:00:00:00:00:12' }] }),
    ];
    (apiClient.getTopologyMap as jest.Mock).mockResolvedValue({ data: map });
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'vm/ns/one')).toBeTruthy());
    const input = screen.getByPlaceholderText('Search name, IP, MAC');
    fireEvent.change(input, { target: { value: '10.0.0.1' } });
    fireEvent.keyDown(input, { key: 'Enter' });
    await waitFor(() => expect(screen.getByTestId('search').textContent).toBe('?vm=ns%2Fone'));
  });

  it('Enter opens the exact MAC match, ignoring case', async () => {
    const map = baseMap();
    map.vms = [
      mapVM('one', 'cudn/net-a', { interfaces: [{ name: 'net0', networkKey: 'cudn/net-a', ip: '', mac: '02:00:00:00:00:1a' }] }),
      mapVM('two', 'cudn/net-a', { interfaces: [{ name: 'net0', networkKey: 'cudn/net-a', ip: '', mac: '02:00:00:00:00:1a:ff' }] }),
    ];
    (apiClient.getTopologyMap as jest.Mock).mockResolvedValue({ data: map });
    const { container } = renderViewer();
    await waitFor(() => expect(nodeEl(container, 'vm/ns/one')).toBeTruthy());
    const input = screen.getByPlaceholderText('Search name, IP, MAC');
    fireEvent.change(input, { target: { value: '02:00:00:00:00:1A' } });
    fireEvent.keyDown(input, { key: 'Enter' });
    await waitFor(() => expect(screen.getByTestId('search').textContent).toBe('?vm=ns%2Fone'));
  });

  it('stops the map poll while ?vm= is set and starts it again when it clears', async () => {
    jest.useFakeTimers();
    try {
      renderViewer('/vpc-networking/topology?vm=ns/vm-a');
      await act(async () => { await jest.advanceTimersByTimeAsync(65000); });
      expect(mapCalls()).toHaveLength(0);
      fireEvent.click(screen.getByRole('button', { name: 'Back to map' }));
      await act(async () => { await jest.advanceTimersByTimeAsync(1000); });
      expect(mapCalls()).toHaveLength(1);
      await act(async () => { await jest.advanceTimersByTimeAsync(31000); });
      expect(mapCalls().length).toBeGreaterThan(1);
    } finally {
      jest.useRealTimers();
    }
  });
});
