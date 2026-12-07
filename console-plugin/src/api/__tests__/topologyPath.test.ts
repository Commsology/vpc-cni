import { renderHook, act, waitFor } from '@testing-library/react';
import { consoleFetch } from '@openshift-console/dynamic-plugin-sdk';
import { fetchVMPath, useTopologyMap, TopologyMap, VMPath, VMNotFoundError } from '../topologyPath';

const mockConsoleFetch = consoleFetch as jest.MockedFunction<typeof consoleFetch>;

const emptyMap: TopologyMap = {
  networks: [],
  vms: [],
  gateways: [],
  subnets: [],
  internet: { floatingIps: [], pars: [] },
};

const ok = (data: unknown) =>
  ({ ok: true, json: () => Promise.resolve(data) }) as unknown as Response;

// consoleFetch rejects on non-2xx with an HttpError: numeric status in
// `code`, the Response in `response`, the parsed body in `json`.
const httpError = (status: number, json: unknown) =>
  Object.assign(new Error(`HTTP ${status}`), { code: status, response: { status }, json });

const urls = () => mockConsoleFetch.mock.calls.map((c) => c[0] as string);

describe('fetchVMPath', () => {
  beforeEach(() => jest.clearAllMocks());

  it('calls GET /topology/vm-path with namespace and name, without refresh by default', async () => {
    const path: VMPath = { namespace: 'vsrx-test', name: 'vsrx', state: 'ok', summary: 's', interfaces: [] };
    mockConsoleFetch.mockResolvedValue(ok(path));

    await expect(fetchVMPath('vsrx-test', 'vsrx')).resolves.toEqual(path);
    expect(urls()[0]).toMatch(/\/topology\/vm-path\?namespace=vsrx-test&name=vsrx$/);
  });

  it('adds refresh=true when asked', async () => {
    mockConsoleFetch.mockResolvedValue(ok({ interfaces: [] }));
    await fetchVMPath('a', 'b', true);
    expect(urls()[0]).toContain('refresh=true');
  });

  it('throws the message from the BFF error envelope', async () => {
    mockConsoleFetch.mockResolvedValue({
      ok: false,
      status: 404,
      statusText: 'Not Found',
      json: () => Promise.resolve({ error: { code: 'NOT_FOUND', message: 'VM not found' } }),
    } as unknown as Response);

    await expect(fetchVMPath('a', 'b')).rejects.toThrow('VM not found');
  });
});

describe('fetchVMPath when consoleFetch rejects', () => {
  beforeEach(() => jest.clearAllMocks());

  it('throws VMNotFoundError for a 404', async () => {
    mockConsoleFetch.mockRejectedValue(httpError(404, { error: { code: 'NOT_FOUND', message: 'VM not found' } }));
    await expect(fetchVMPath('a', 'b')).rejects.toBeInstanceOf(VMNotFoundError);
  });

  it('says the user has no access for a 403', async () => {
    mockConsoleFetch.mockRejectedValue(httpError(403, { error: 'forbidden' }));
    await expect(fetchVMPath('a', 'b')).rejects.toThrow('You do not have access to VPC networking.');
  });
});

describe('useTopologyMap', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    jest.useFakeTimers();
    mockConsoleFetch.mockResolvedValue(ok(emptyMap));
  });
  afterEach(() => jest.useRealTimers());

  it('loads the map once on mount without refresh', async () => {
    const { result } = renderHook(() => useTopologyMap(0));
    expect(result.current.loading).toBe(true);
    await waitFor(() => expect(result.current.data).toEqual(emptyMap));
    expect(result.current.loading).toBe(false);
    expect(urls()).toHaveLength(1);
    expect(urls()[0]).toMatch(/\/topology\/map$/);
  });

  it('keeps the warning state, the VM out and in lines and the network VPC fields as the server sends them', async () => {
    const map: TopologyMap = {
      ...emptyMap,
      networks: [
        {
          key: 'cudn/vsrx-north',
          name: 'vsrx-north',
          namespace: '',
          kind: 'ClusterUserDefinedNetwork',
          topology: 'Localnet',
          management: 'not-managed',
          state: 'none',
          subnetId: '',
          cidr: '10.20.30.0/24',
          vlan: '190',
          subnetName: 'vsrx-north-sn',
          subnetSource: 'seen-through-vms',
          gatewayName: '',
        },
      ],
      vms: [
        {
          namespace: 'e2e-t10d',
          name: 't10d-vm',
          state: 'warning',
          running: true,
          interfaces: [],
          out: { state: 'warning', text: 'no way out: no floating IP and no public gateway' },
          in: { state: 'none', text: 'no inbound path' },
        },
      ],
    };
    mockConsoleFetch.mockResolvedValue(ok(map));
    const { result } = renderHook(() => useTopologyMap(0));
    await waitFor(() => expect(result.current.data).toEqual(map));
    expect(result.current.data!.vms[0].out!.state).toBe('warning');
    expect(result.current.data!.networks[0].subnetSource).toBe('seen-through-vms');
  });

  it('polls every 30 seconds without refresh', async () => {
    renderHook(() => useTopologyMap(0));
    await waitFor(() => expect(urls()).toHaveLength(1));
    await act(async () => {
      jest.advanceTimersByTime(30000);
    });
    await waitFor(() => expect(urls()).toHaveLength(2));
    expect(urls()[1]).toMatch(/\/topology\/map$/);
  });

  it('sends refresh=true once when the nonce changes, then polls without it', async () => {
    const { rerender } = renderHook(({ n }) => useTopologyMap(n), { initialProps: { n: 0 } });
    await waitFor(() => expect(urls()).toHaveLength(1));

    rerender({ n: 1 });
    await waitFor(() => expect(urls()).toHaveLength(2));
    expect(urls()[1]).toMatch(/\/topology\/map\?refresh=true$/);

    await act(async () => {
      jest.advanceTimersByTime(30000);
    });
    await waitFor(() => expect(urls()).toHaveLength(3));
    expect(urls()[2]).toMatch(/\/topology\/map$/);
  });

  it('stops polling on unmount', async () => {
    const { unmount } = renderHook(() => useTopologyMap(0));
    await waitFor(() => expect(urls()).toHaveLength(1));
    unmount();
    expect(jest.getTimerCount()).toBe(0);
    jest.advanceTimersByTime(90000);
    expect(urls()).toHaveLength(1);
  });

  it('says the user has no access when the map answers 403', async () => {
    mockConsoleFetch.mockRejectedValue(httpError(403, { error: 'forbidden' }));
    const { result } = renderHook(() => useTopologyMap(0));
    await waitFor(() => expect(result.current.error).toBe('You do not have access to VPC networking.'));
  });

  it('gives a clear message when the map answers 5xx', async () => {
    mockConsoleFetch.mockRejectedValue(httpError(500, { error: { code: 'INTERNAL', message: 'internal error' } }));
    const { result } = renderHook(() => useTopologyMap(0));
    await waitFor(() =>
      expect(result.current.error).toBe('The VPC networking service failed (HTTP 500). Try again in a moment.'),
    );
  });

  it('sends refresh=true once only: a resume after a Refresh uses the cache', async () => {
    const { rerender } = renderHook(({ n, p }) => useTopologyMap(n, p), { initialProps: { n: 0, p: false } });
    await waitFor(() => expect(urls()).toHaveLength(1));
    rerender({ n: 1, p: false });
    await waitFor(() => expect(urls()).toHaveLength(2));
    expect(urls()[1]).toMatch(/refresh=true$/);

    rerender({ n: 1, p: true });
    rerender({ n: 1, p: false });
    await waitFor(() => expect(urls()).toHaveLength(3));
    expect(urls()[2]).toMatch(/\/topology\/map$/);
  });

  it('reports the BFF error message and keeps the last good data', async () => {
    const { result } = renderHook(() => useTopologyMap(0));
    await waitFor(() => expect(result.current.data).toEqual(emptyMap));

    mockConsoleFetch.mockResolvedValue({
      ok: false,
      status: 500,
      statusText: 'Internal Server Error',
      json: () => Promise.resolve({ error: { code: 'INTERNAL', message: 'internal error' } }),
    } as unknown as Response);
    await act(async () => {
      jest.advanceTimersByTime(30000);
    });
    await waitFor(() => expect(result.current.error).toBe('internal error'));
    expect(result.current.data).toEqual(emptyMap);
  });
});

describe('useTopologyMap while VPC data loads', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    jest.useFakeTimers();
  });
  afterEach(() => jest.useRealTimers());

  it('asks again after 2 seconds from the cache, then goes back to the 30-second poll', async () => {
    mockConsoleFetch
      .mockResolvedValueOnce(ok({ ...emptyMap, vpcPending: true }))
      .mockResolvedValue(ok(emptyMap));
    const { result } = renderHook(() => useTopologyMap(0));
    await act(async () => { await jest.advanceTimersByTimeAsync(0); });
    expect(result.current.data?.vpcPending).toBe(true);

    await act(async () => { await jest.advanceTimersByTimeAsync(1999); });
    expect(urls()).toHaveLength(1);
    await act(async () => { await jest.advanceTimersByTimeAsync(1); });
    expect(urls()).toHaveLength(2);
    expect(urls()[1]).toMatch(/\/topology\/map$/);
    expect(result.current.data?.vpcPending).toBeUndefined();

    // No more 2-second retries; the next request is the 30-second poll.
    await act(async () => { await jest.advanceTimersByTimeAsync(27999); });
    expect(urls()).toHaveLength(2);
    await act(async () => { await jest.advanceTimersByTimeAsync(1); });
    expect(urls()).toHaveLength(3);
  });

  it('retries a pending refresh without refresh=true', async () => {
    mockConsoleFetch.mockResolvedValue(ok(emptyMap));
    const { rerender } = renderHook(({ n }) => useTopologyMap(n), { initialProps: { n: 0 } });
    await waitFor(() => expect(urls()).toHaveLength(1));
    mockConsoleFetch.mockResolvedValueOnce(ok({ ...emptyMap, vpcPending: true }));
    rerender({ n: 1 });
    await waitFor(() => expect(urls()).toHaveLength(2));
    expect(urls()[1]).toContain('refresh=true');
    await act(async () => { await jest.advanceTimersByTimeAsync(2000); });
    expect(urls()).toHaveLength(3);
    expect(urls()[2]).toMatch(/\/topology\/map$/);
  });

  it('clears the retry on unmount', async () => {
    mockConsoleFetch.mockResolvedValue(ok({ ...emptyMap, vpcPending: true }));
    const { result, unmount } = renderHook(() => useTopologyMap(0));
    await waitFor(() => expect(result.current.data?.vpcPending).toBe(true));
    unmount();
    expect(jest.getTimerCount()).toBe(0);
    await act(async () => { await jest.advanceTimersByTimeAsync(10000); });
    expect(urls()).toHaveLength(1);
  });
});

describe('useTopologyMap pending retries', () => {
  beforeEach(() => {
    jest.clearAllMocks();
    jest.useFakeTimers();
  });
  afterEach(() => jest.useRealTimers());

  const advance = async (ms: number) => {
    await act(async () => { await jest.advanceTimersByTimeAsync(ms); });
  };

  it('backs off 2, 4 and 8 seconds on repeated pending answers, then keeps to the 30-second poll', async () => {
    mockConsoleFetch.mockResolvedValue(ok({ ...emptyMap, vpcPending: true }));
    renderHook(() => useTopologyMap(0));
    await advance(0);
    const at = async (ms: number, calls: number) => {
      await advance(ms);
      expect(urls()).toHaveLength(calls);
    };
    expect(urls()).toHaveLength(1); // t=0
    await at(1999, 1);
    await at(1, 2); // t=2s
    await at(3999, 2);
    await at(1, 3); // t=6s
    await at(7999, 3);
    await at(1, 4); // t=14s
    await at(15999, 4);
    await at(1, 5); // t=30s poll
    await at(29999, 5);
    await at(1, 6); // t=60s poll, no extra retries
    expect(urls().every((u) => /\/topology\/map$/.test(u))).toBe(true);
  });

  it('starts the back-off again after VPC data has arrived', async () => {
    mockConsoleFetch
      .mockResolvedValueOnce(ok({ ...emptyMap, vpcPending: true }))
      .mockResolvedValueOnce(ok(emptyMap))
      .mockResolvedValue(ok({ ...emptyMap, vpcPending: true }));
    renderHook(() => useTopologyMap(0));
    await advance(0);
    await advance(2000);
    expect(urls()).toHaveLength(2);
    await advance(28000); // t=30s poll answers pending
    expect(urls()).toHaveLength(3);
    await advance(2000); // retry after 2 s, not 4 s
    expect(urls()).toHaveLength(4);
  });

  it('drops the answer and retry of a load that a newer load has superseded', async () => {
    let resolveSlow: (r: Response) => void = () => undefined;
    mockConsoleFetch
      .mockImplementationOnce(() => new Promise<Response>((r) => { resolveSlow = r; }))
      .mockResolvedValue(ok(emptyMap));
    const { result } = renderHook(() => useTopologyMap(0));
    await advance(30000); // the poll overtakes the slow first load
    expect(urls()).toHaveLength(2);
    expect(result.current.data).toEqual(emptyMap);

    await act(async () => { resolveSlow(ok({ ...emptyMap, vpcPending: true })); });
    expect(result.current.data?.vpcPending).toBeUndefined();
    await advance(10000);
    expect(urls()).toHaveLength(2);
  });

  it('never sends a request after unmount, even when a load answers pending late', async () => {
    let resolveSlow: (r: Response) => void = () => undefined;
    mockConsoleFetch.mockImplementationOnce(() => new Promise<Response>((r) => { resolveSlow = r; }));
    const { unmount } = renderHook(() => useTopologyMap(0));
    await advance(0);
    unmount();
    await act(async () => { resolveSlow(ok({ ...emptyMap, vpcPending: true })); });
    expect(jest.getTimerCount()).toBe(0);
    await advance(60000);
    expect(urls()).toHaveLength(1);
  });
});
