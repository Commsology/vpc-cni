import React from 'react';
import { render, screen } from '@testing-library/react';
import '@testing-library/jest-dom';
import { useAccessReview } from '@openshift-console/dynamic-plugin-sdk';
import LoadBalancersListPage from '../LoadBalancersListPage';

const navigate = jest.fn();
jest.mock('react-router-dom-v5-compat', () => ({ useNavigate: () => navigate }));
jest.mock('../../components/VPCNetworkingShell', () => ({ __esModule: true, default: ({ children }: any) => <div>{children}</div> }));

let loadBalancers: any[] | null;
jest.mock('../../api/hooks', () => ({
  useLoadBalancers: () => ({ loadBalancers, loading: false, error: null, refetch: jest.fn() }),
}));

const mockAccess = useAccessReview as jest.Mock;

const lb = (name: string, exposure: string, over: any = {}) => ({
  metadata: { name, namespace: 'team-a' },
  spec: { exposure, placement: { network: 'vlan100' }, listeners: [], pools: [] },
  status: {
    phase: 'Ready',
    vpcLoadBalancer: { hostname: `${name}.lb.example` },
    pools: [{ name: 'web', members: [{ address: '10.0.0.5', port: 80, weight: 0, health: 'ok' }, { address: '10.0.0.6', port: 80, weight: 0, health: 'faulted' }] }],
  },
  ...over,
});

beforeEach(() => {
  jest.clearAllMocks();
  mockAccess.mockReturnValue([true, false]);
  loadBalancers = [lb('web', 'public'), lb('api', 'vpc', { status: { phase: 'Failed' } })];
});

describe('LoadBalancersListPage', () => {
  it('shows each load balancer with who connects, phase, address and healthy members', () => {
    render(<LoadBalancersListPage />);
    expect(screen.getByText('web')).toBeInTheDocument();
    expect(screen.getByText('Internet')).toBeInTheDocument();
    expect(screen.getByText('VPC')).toBeInTheDocument();
    expect(screen.getByText('Ready')).toBeInTheDocument();
    expect(screen.getByText('Failed')).toBeInTheDocument();
    expect(screen.getByText('web.lb.example')).toBeInTheDocument();
    expect(screen.getByText('1/2')).toBeInTheDocument();
  });

  it('shows a gateway load balancer at its gateway address', () => {
    loadBalancers = [
      lb('dns', 'segment', { status: { phase: 'Ready', engine: 'gateway', gateway: { name: 'gw1', address: '10.1.0.10', reachable: 'segment' } } }),
    ];
    render(<LoadBalancersListPage />);
    expect(screen.getByText('VMs on a network')).toBeInTheDocument();
    expect(screen.getByText('10.1.0.10')).toBeInTheDocument();
  });

  it('asks for the cluster-wide write right and shows Create only with it', () => {
    render(<LoadBalancersListPage />);
    expect(mockAccess).toHaveBeenCalledWith({ group: 'vpc.rovs.ibm.com', resource: 'vpcnetworking', verb: 'update' });
    screen.getByRole('button', { name: 'Create load balancer' }).click();
    expect(navigate).toHaveBeenCalledWith('/vpc-networking/load-balancers/~new');
  });

  it('hides Create from users who may not write', () => {
    mockAccess.mockReturnValue([false, false]);
    render(<LoadBalancersListPage />);
    expect(screen.queryByRole('button', { name: 'Create load balancer' })).toBeNull();
  });

  it('says when there are none', () => {
    loadBalancers = [];
    render(<LoadBalancersListPage />);
    expect(screen.getByText('No load balancers yet.')).toBeInTheDocument();
  });
});
