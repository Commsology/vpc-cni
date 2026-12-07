import React from 'react';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/react';
import '@testing-library/jest-dom';
import { useAccessReview } from '@openshift-console/dynamic-plugin-sdk';
import LoadBalancerDetailPage from '../LoadBalancerDetailPage';

const navigate = jest.fn();
let search = '?namespace=team-a';
jest.mock('react-router-dom-v5-compat', () => ({
  useNavigate: () => navigate,
  useParams: () => ({ name: 'web' }),
  useLocation: () => ({ search }),
  Link: ({ children, to }: any) => <a href={to}>{children}</a>,
}));
jest.mock('../../components/VPCNetworkingShell', () => ({ __esModule: true, default: ({ children }: any) => <div>{children}</div> }));

let loadBalancer: any;
let members: any;
jest.mock('../../api/hooks', () => ({
  useLoadBalancer: () => ({ loadBalancer, loading: false, error: null, refetch: jest.fn() }),
  useLoadBalancerMembers: () => ({ members, loading: false, error: null, refetch: jest.fn() }),
}));
const deleteLoadBalancer = jest.fn();
jest.mock('../../api/client', () => ({
  __esModule: true,
  apiClient: { deleteLoadBalancer: (...a: unknown[]) => deleteLoadBalancer(...a) },
  default: { deleteLoadBalancer: (...a: unknown[]) => deleteLoadBalancer(...a) },
}));

const mockAccess = useAccessReview as jest.Mock;

beforeEach(() => {
  jest.clearAllMocks();
  search = '?namespace=team-a';
  mockAccess.mockReturnValue([true, false]);
  deleteLoadBalancer.mockResolvedValue({ data: null });
  loadBalancer = {
    metadata: { name: 'web', namespace: 'team-a' },
    spec: {
      exposure: 'vpc',
      placement: { network: 'vlan100' },
      listeners: [{ name: 'http', protocol: 'http', port: 80, pool: 'web' }],
      pools: [{ name: 'web', protocol: 'http', members: { selector: {}, network: 'vlan100', port: 8080 }, monitor: { type: 'http' } }],
    },
    status: { phase: 'Failed', message: 'pools[0].members.static[0]: 192.0.2.1 is not in a network of this namespace' },
  };
  members = {
    source: 'vpc',
    stale: false,
    pools: [
      {
        name: 'web',
        members: [
          { vm: 'web1', address: '10.0.0.5', port: 8080, weight: 0, health: 'ok' },
          { vm: 'web2', address: '10.0.0.6', port: 8080, weight: 0, health: 'faulted' },
          { address: '10.0.0.7', port: 8080, weight: 0, health: 'unknown' },
        ],
      },
    ],
  };
});

describe('LoadBalancerDetailPage', () => {
  it('shows the phase and the reason of a failed load balancer', () => {
    render(<LoadBalancerDetailPage />);
    expect(screen.getByText('Failed')).toBeInTheDocument();
    expect(screen.getByText(/is not in a network of this namespace/)).toBeInTheDocument();
  });

  it('lists the listeners', () => {
    render(<LoadBalancerDetailPage />);
    const table = screen.getByRole('grid', { name: 'Listeners' });
    expect(within(table).getAllByText('http')).toHaveLength(2);
    expect(within(table).getByText('80')).toBeInTheDocument();
  });

  it('shows each member with its health', () => {
    render(<LoadBalancerDetailPage />);
    const table = screen.getByRole('grid', { name: 'Members of pool web' });
    expect(within(table).getByText('web1')).toBeInTheDocument();
    expect(within(table).getByText('Healthy')).toBeInTheDocument();
    expect(within(table).getByText('Failing')).toBeInTheDocument();
    expect(within(table).getByText('Unknown')).toBeInTheDocument();
  });

  it('warns when health is from the last check', () => {
    members = { ...members, source: 'status', stale: true };
    render(<LoadBalancerDetailPage />);
    expect(screen.getByText('Health is from the last check, the VPC could not be read now.')).toBeInTheDocument();
  });

  it('hides Edit and Delete from users who may not write', () => {
    mockAccess.mockReturnValue([false, false]);
    render(<LoadBalancerDetailPage />);
    expect(screen.queryByRole('button', { name: 'Edit' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Delete' })).toBeNull();
  });

  it('deletes after a confirm that names the load balancer, then goes back to the list', async () => {
    render(<LoadBalancerDetailPage />);
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }));
    const dialog = screen.getByRole('dialog');
    expect(within(dialog).getByText(/web/)).toBeInTheDocument();
    expect(deleteLoadBalancer).not.toHaveBeenCalled();
    fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }));
    await waitFor(() => expect(deleteLoadBalancer).toHaveBeenCalledWith('web', 'team-a'));
    await waitFor(() => expect(navigate).toHaveBeenCalledWith('/vpc-networking/load-balancers'));
  });

  it('goes to the edit form', () => {
    render(<LoadBalancerDetailPage />);
    fireEvent.click(screen.getByRole('button', { name: 'Edit' }));
    expect(navigate).toHaveBeenCalledWith('/vpc-networking/load-balancers/web/edit?namespace=team-a');
  });

  it('shows a condition that is not met, such as members the security group does not admit', () => {
    loadBalancer.status = {
      phase: 'Ready',
      conditions: [
        { type: 'EngineReady', status: 'True', reason: 'Active' },
        { type: 'MembersReachable', status: 'False', reason: 'Blocked', message: 'web1: the security group does not admit the load balancer on port 8080' },
      ],
    };
    render(<LoadBalancerDetailPage />);
    expect(screen.getByText(/does not admit the load balancer on port 8080/)).toBeInTheDocument();
    expect(screen.queryByText('Active')).toBeNull();
  });

  it('shows the gateway and network of a gateway load balancer', () => {
    loadBalancer.spec.exposure = 'segment';
    loadBalancer.spec.placement = { gateway: 'gw1', network: 'l2a' };
    loadBalancer.status = { phase: 'Ready', engine: 'gateway', gateway: { name: 'gw1', address: '10.1.0.1', reachable: 'segment' } };
    members = { source: 'status', stale: false, message: "Health is the gateway router's report, refreshed every minute.", pools: [] };
    render(<LoadBalancerDetailPage />);
    expect(screen.getByText('gateway gw1, network l2a')).toBeInTheDocument();
    expect(screen.getByText('10.1.0.1')).toBeInTheDocument();
  });

  it('says the link names no namespace instead of looking in another one', () => {
    search = '';
    render(<LoadBalancerDetailPage />);
    expect(screen.getByText('This link does not name a namespace. Open the load balancer from the list.')).toBeInTheDocument();
    expect(screen.queryByRole('heading', { name: 'web' })).toBeNull();
  });
});
