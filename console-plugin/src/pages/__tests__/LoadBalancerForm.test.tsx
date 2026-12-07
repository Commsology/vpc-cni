import React from 'react';
import { render, screen, fireEvent, act, waitFor, within } from '@testing-library/react';
import '@testing-library/jest-dom';
import LoadBalancerFormPage from '../LoadBalancerFormPage';

const navigate = jest.fn();
let params: Record<string, string> = {};
let search = '';
jest.mock('react-router-dom-v5-compat', () => ({
  useNavigate: () => navigate,
  useParams: () => params,
  useLocation: () => ({ search }),
}));
jest.mock('../../components/VPCNetworkingShell', () => ({ __esModule: true, default: ({ children }: any) => <div>{children}</div> }));

let loadBalancer: any;
jest.mock('../../api/hooks', () => ({
  useLoadBalancer: () => ({ loadBalancer, loading: false, error: null, refetch: jest.fn() }),
  useNetworkDefinitions: () => ({
    networks: [
      { name: 'vlan100', kind: 'ClusterUserDefinedNetwork', topology: 'LocalNet' },
      { name: 'vlan200', kind: 'ClusterUserDefinedNetwork', topology: 'LocalNet' },
      { name: 'l2-only', kind: 'ClusterUserDefinedNetwork', topology: 'Layer2' },
    ],
    loading: false,
    error: null,
    refetch: jest.fn(),
  }),
  useNamespaces: () => ({ namespaces: [{ name: 'team-a' }], loading: false, error: null }),
  useNetworkGateways: () => ({
    networkGateways: [
      { name: 'gw1', namespace: 'team-a', networks: [{ name: 'l2a', address: '10.1.0.1/24' }], floatingIP: '149.81.1.2' },
      { name: 'other', namespace: 'team-b', networks: [{ name: 'l2b', address: '10.2.0.1/24' }] },
    ],
    loading: false,
    error: null,
    refetch: jest.fn(),
  }),
}));
const createLoadBalancer = jest.fn();
const updateLoadBalancer = jest.fn();
const previewLoadBalancerMembers = jest.fn();
jest.mock('../../api/client', () => {
  const client = {
    createLoadBalancer: (...a: unknown[]) => createLoadBalancer(...a),
    updateLoadBalancer: (...a: unknown[]) => updateLoadBalancer(...a),
    previewLoadBalancerMembers: (...a: unknown[]) => previewLoadBalancerMembers(...a),
  };
  return { __esModule: true, apiClient: client, default: client };
});

const existing = (exposure: string) => ({
  metadata: { name: 'web', namespace: 'team-a', resourceVersion: '9', generation: 4 },
  spec: {
    exposure,
    placement: { network: 'vlan100' },
    listeners: [{ name: 'http', protocol: 'http', port: 80, pool: 'web', rules: [{ name: 'deny', match: { path: '/x' }, action: 'reject' }] }],
    pools: [
      {
        name: 'web',
        protocol: 'http',
        algorithm: 'round_robin',
        members: { selector: { matchLabels: { app: 'web' } }, network: 'vlan100', port: 8080, static: [{ address: '10.0.0.50' }] },
        monitor: { type: 'http', path: '/' },
      },
    ],
  },
});

const flush = async () => {
  await act(async () => {
    jest.advanceTimersByTime(600);
  });
};

const type = (label: string, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } });

// fillNew fills a valid new load balancer except who connects.
const fillNew = () => {
  type('Name', 'web');
  type('Namespace', 'team-a');
  type('Network', 'vlan100');
  type('Pool 1 name', 'web');
  type('Pool 1 network', 'vlan100');
  type('Pool 1 port', '8080');
  type('Pool 1 label 1 key', 'app');
  type('Pool 1 label 1 value', 'web');
  type('Listener 1 name', 'http');
  type('Listener 1 port', '80');
  type('Listener 1 pool', 'web');
};

beforeEach(() => {
  jest.useFakeTimers();
  jest.clearAllMocks();
  params = {};
  search = '';
  loadBalancer = null;
  createLoadBalancer.mockResolvedValue({ data: {} });
  updateLoadBalancer.mockResolvedValue({ data: {} });
  previewLoadBalancerMembers.mockResolvedValue({ data: { members: [{ vm: 'web1', address: '10.0.0.5' }] } });
});

afterEach(() => jest.useRealTimers());

describe('LoadBalancerFormPage', () => {
  it('offers three choices of who connects, none chosen', () => {
    render(<LoadBalancerFormPage />);
    const internet = screen.getByLabelText('The internet') as HTMLInputElement;
    const vpc = screen.getByLabelText('The VPC') as HTMLInputElement;
    const segment = screen.getByLabelText('VMs on a network') as HTMLInputElement;
    expect(internet.checked || vpc.checked || segment.checked).toBe(false);
    expect(segment).toBeEnabled();
    expect(screen.queryByText(/not built yet/)).toBeNull();
  });

  it('keeps Create disabled until who connects is chosen', async () => {
    render(<LoadBalancerFormPage />);
    fillNew();
    await flush();
    expect(screen.getByRole('button', { name: 'Create' })).toBeDisabled();
    fireEvent.click(screen.getByLabelText('The VPC'));
    await flush();
    expect(screen.getByRole('button', { name: 'Create' })).toBeEnabled();
  });

  it('creates a private load balancer at once', async () => {
    render(<LoadBalancerFormPage />);
    fillNew();
    fireEvent.click(screen.getByLabelText('The VPC'));
    await flush();
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(createLoadBalancer).toHaveBeenCalledTimes(1));
    const sent = createLoadBalancer.mock.calls[0][0];
    expect(sent.spec.exposure).toBe('vpc');
    expect(sent.spec.pools[0].members.selector).toEqual({ matchLabels: { app: 'web' } });
    await waitFor(() => expect(navigate).toHaveBeenCalledWith('/vpc-networking/load-balancers'));
  });

  it('asks a second time before it puts VMs on the internet', async () => {
    render(<LoadBalancerFormPage />);
    fillNew();
    fireEvent.click(screen.getByLabelText('The internet'));
    await flush();
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    const dialog = screen.getByRole('dialog');
    expect(within(dialog).getByText(/This puts the selected VMs on the internet\./)).toBeInTheDocument();
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
    expect(createLoadBalancer).not.toHaveBeenCalled();

    fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    fireEvent.click(within(screen.getByRole('dialog')).getByRole('button', { name: 'Put on the internet' }));
    await waitFor(() => expect(createLoadBalancer).toHaveBeenCalledTimes(1));
  });

  it('asks before a change of who connects rebuilds the load balancer', async () => {
    params = { name: 'web' };
    search = '?namespace=team-a';
    loadBalancer = existing('public');
    render(<LoadBalancerFormPage />);
    fireEvent.click(screen.getByLabelText('The VPC'));
    await flush();
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    const dialog = screen.getByRole('dialog');
    expect(within(dialog).getByText(/The load balancer is rebuilt and its address changes\./)).toBeInTheDocument();
    expect(updateLoadBalancer).not.toHaveBeenCalled();
    fireEvent.click(within(dialog).getByRole('button', { name: 'Rebuild' }));
    await waitFor(() => expect(updateLoadBalancer).toHaveBeenCalledTimes(1));
    expect(updateLoadBalancer.mock.calls[0][0].metadata.generation).toBe(4);
  });

  it('asks before a change of placement rebuilds the load balancer', async () => {
    params = { name: 'web' };
    search = '?namespace=team-a';
    loadBalancer = existing('vpc');
    render(<LoadBalancerFormPage />);
    type('Network', 'vlan200');
    await flush();
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    const dialog = screen.getByRole('dialog');
    expect(within(dialog).getByText(/The load balancer is rebuilt and its address changes\./)).toBeInTheDocument();
    expect(updateLoadBalancer).not.toHaveBeenCalled();
  });

  it('keeps listeners on a pool when the pool is renamed', async () => {
    params = { name: 'web' };
    search = '?namespace=team-a';
    loadBalancer = existing('vpc');
    render(<LoadBalancerFormPage />);
    type('Pool 1 name', 'www');
    expect((screen.getByLabelText('Listener 1 pool') as HTMLSelectElement).value).toBe('www');
  });

  it('saves an edit that keeps who connects without a confirm, keeping rules and static members', async () => {
    params = { name: 'web' };
    search = '?namespace=team-a';
    loadBalancer = existing('vpc');
    render(<LoadBalancerFormPage />);
    expect(screen.getByText('listener http: 1 rule')).toBeInTheDocument();
    expect(screen.getByText('pool web: static member 10.0.0.50')).toBeInTheDocument();
    await flush();
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() => expect(updateLoadBalancer).toHaveBeenCalledTimes(1));
    const sent = updateLoadBalancer.mock.calls[0][0];
    expect(sent.spec.listeners[0].rules).toEqual(existing('vpc').spec.listeners[0].rules);
    expect(sent.spec.pools[0].members.static).toEqual([{ address: '10.0.0.50' }]);
  });

  it('shows the VMs a pool takes now', async () => {
    render(<LoadBalancerFormPage />);
    fillNew();
    await flush();
    await waitFor(() => expect(screen.getByText('web1')).toBeInTheDocument());
    expect(previewLoadBalancerMembers).toHaveBeenCalledWith('team-a', expect.objectContaining({ name: 'web' }));
  });

  it('says a pool without labels has no VMs, without asking the server', async () => {
    render(<LoadBalancerFormPage />);
    type('Namespace', 'team-a');
    await flush();
    expect(screen.getByText('No labels: this pool has no VMs.')).toBeInTheDocument();
    expect(previewLoadBalancerMembers).not.toHaveBeenCalled();
  });

  it('previews a pool that picks VMs only by advanced label rules', async () => {
    params = { name: 'web' };
    search = '?namespace=team-a';
    loadBalancer = existing('vpc');
    loadBalancer.spec.pools[0].members.selector = { matchExpressions: [{ key: 'tier', operator: 'In', values: ['web'] }] };
    render(<LoadBalancerFormPage />);
    await flush();
    expect(screen.queryByText('No labels: this pool has no VMs.')).toBeNull();
    await waitFor(() => expect(screen.getByText('web1')).toBeInTheDocument());
    expect(screen.getByText('pool web: 1 advanced label rule')).toBeInTheDocument();
  });

  it('lists the namespace of an edit once', () => {
    params = { name: 'web' };
    search = '?namespace=team-a';
    loadBalancer = existing('vpc');
    render(<LoadBalancerFormPage />);
    const options = within(screen.getByLabelText('Namespace')).getAllByRole('option');
    expect(options.filter((o) => (o as HTMLOptionElement).value === 'team-a')).toHaveLength(1);
  });

  // fillGateway fills a valid segment load balancer in gateway gw1.
  const fillGateway = () => {
    type('Name', 'web');
    type('Namespace', 'team-a');
    fireEvent.click(screen.getByLabelText('VMs on a network'));
    fireEvent.click(screen.getByLabelText('In a gateway'));
    type('Gateway', 'gw1');
    type('Gateway network', 'l2a');
    type('Pool 1 name', 'web');
    type('Pool 1 network', 'l2a');
    type('Pool 1 port', '8080');
    type('Pool 1 label 1 key', 'app');
    type('Pool 1 label 1 value', 'web');
    type('Listener 1 name', 'http');
    type('Listener 1 port', '80');
    type('Listener 1 pool', 'web');
  };

  it('asks the gateway for the VMs it finds by DHCP lease', async () => {
    render(<LoadBalancerFormPage />);
    fillGateway();
    await flush();
    await waitFor(() =>
      expect(previewLoadBalancerMembers).toHaveBeenLastCalledWith('team-a', expect.objectContaining({ name: 'web' }), 'gw1'),
    );
  });

  it('says VMs found by DHCP lease may be missing when the gateway router cannot be read', async () => {
    previewLoadBalancerMembers.mockResolvedValue({ data: { members: [], leasesUnreadable: true } });
    render(<LoadBalancerFormPage />);
    fillGateway();
    await flush();
    await waitFor(() =>
      expect(screen.getByText(/The gateway router cannot be read, so VMs that get their address from its DHCP are not shown/)).toBeInTheDocument(),
    );
  });

  it('serves VMs on a network from a gateway, offering only the namespace\'s gateways and their networks', async () => {
    render(<LoadBalancerFormPage />);
    fillGateway();
    const gws = within(screen.getByLabelText('Gateway')).getAllByRole('option').map((o) => (o as HTMLOptionElement).value);
    expect(gws).toEqual(['', 'gw1']);
    const nets = within(screen.getByLabelText('Gateway network')).getAllByRole('option').map((o) => (o as HTMLOptionElement).value);
    expect(nets).toEqual(['', 'l2a']);
    type('Address', '10.1.0.10');
    await flush();
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(createLoadBalancer).toHaveBeenCalledTimes(1));
    const sent = createLoadBalancer.mock.calls[0][0];
    expect(sent.spec.exposure).toBe('segment');
    expect(sent.spec.placement).toEqual({ gateway: 'gw1', network: 'l2a', vip: '10.1.0.10' });
  });

  it('offers udp listeners, udp pools and a udp health check', async () => {
    render(<LoadBalancerFormPage />);
    fillGateway();
    type('Listener 1 protocol', 'udp');
    type('Pool 1 protocol', 'udp');
    type('Pool 1 health check type', 'udp');
    await flush();
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(createLoadBalancer).toHaveBeenCalledTimes(1));
    const sent = createLoadBalancer.mock.calls[0][0];
    expect(sent.spec.listeners[0].protocol).toBe('udp');
    expect(sent.spec.pools[0].monitor.type).toBe('udp');
  });

  it('asks for a TLS Secret, not a Secrets Manager certificate, for https in a gateway', () => {
    render(<LoadBalancerFormPage />);
    fillGateway();
    type('Listener 1 protocol', 'https');
    expect(screen.getByLabelText('Listener 1 TLS Secret')).toBeInTheDocument();
    expect(screen.queryByLabelText('Listener 1 certificate CRN')).toBeNull();
  });

  it('offers the source address: the gateway\'s or the client\'s', async () => {
    render(<LoadBalancerFormPage />);
    fillGateway();
    fireEvent.click(screen.getByLabelText("The client's address"));
    await flush();
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    await waitFor(() => expect(createLoadBalancer).toHaveBeenCalledTimes(1));
    expect(createLoadBalancer.mock.calls[0][0].spec.sourceNAT).toBe('transparent');
  });

  it('puts a public load balancer in a gateway on its floating IP, after the second confirm', async () => {
    render(<LoadBalancerFormPage />);
    fillGateway();
    fireEvent.click(screen.getByLabelText('The internet'));
    expect(screen.queryByLabelText('Gateway network')).toBeNull();
    expect(screen.getByText('Listens on the floating IP 149.81.1.2.')).toBeInTheDocument();
    await flush();
    fireEvent.click(screen.getByRole('button', { name: 'Create' }));
    expect(within(screen.getByRole('dialog')).getByText(/This puts the selected VMs on the internet\./)).toBeInTheDocument();
    expect(createLoadBalancer).not.toHaveBeenCalled();
  });

  it('explains a save refused because someone else changed the load balancer', async () => {
    params = { name: 'web' };
    search = '?namespace=team-a';
    loadBalancer = existing('vpc');
    updateLoadBalancer.mockResolvedValue({ error: { code: 'CONFLICT', message: 'conflict', status: 409 } });
    render(<LoadBalancerFormPage />);
    await flush();
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));
    await waitFor(() =>
      expect(screen.getByText('Someone changed this load balancer since you opened it. Reload to see their change.')).toBeInTheDocument(),
    );
  });

  it('places by network or by subnet ID, offering only LocalNet networks', () => {
    render(<LoadBalancerFormPage />);
    const select = screen.getByLabelText('Network') as HTMLSelectElement;
    const options = Array.from(select.options).map((o) => o.value);
    expect(options).toContain('vlan100');
    expect(options).not.toContain('l2-only');
    fireEvent.click(screen.getByLabelText('A VPC subnet ID'));
    expect(screen.getByLabelText('Subnet ID')).toBeInTheDocument();
    expect(screen.queryByLabelText('Network')).toBeNull();
  });
});
