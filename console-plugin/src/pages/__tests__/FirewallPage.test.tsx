import React from 'react';
import { render, screen, fireEvent, within, waitFor } from '@testing-library/react';
import { useAccessReview } from '@openshift-console/dynamic-plugin-sdk';
import FirewallPage from '../FirewallPage';
import { setFirewallPolicySuspended, deleteFirewallPolicy } from '../../api/k8s';

const navigate = jest.fn();
jest.mock('react-router-dom-v5-compat', () => ({
  useNavigate: () => navigate,
  Link: ({ children, to }: any) => <a href={to}>{children}</a>,
}));
jest.mock('../../components/VPCNetworkingShell', () => ({ __esModule: true, default: ({ children }: any) => <div>{children}</div> }));
jest.mock('../../api/k8s', () => ({
  setFirewallPolicySuspended: jest.fn().mockResolvedValue({}),
  deleteFirewallPolicy: jest.fn().mockResolvedValue(undefined),
}));

const mockAccess = useAccessReview as jest.Mock;
const refetch = jest.fn();
let view: any;
let hookState: any;
jest.mock('../../api/hooks', () => ({
  useFirewallRules: () => hookState,
}));

const row = (over: any) => ({
  position: 1,
  category: 'Application',
  policy: 'web',
  sequence: 10,
  rule: 'allow-https',
  appliedTo: ['group:web'],
  direction: 'in',
  action: 'allow',
  peers: ['any'],
  services: ['TCP 443'],
  disabled: false,
  suspended: false,
  running: true,
  layers: [{ layer: 'OVN', state: 'Enforced', objects: ['fw-web-abc'] }],
  ...over,
});

const baseView = () => ({
  rows: [
    row({ position: 1, policy: 'broken', rule: 'r-broken', running: false, layers: [{ layer: 'OVN', state: 'NotEnforceable', reason: 'peer group missing' }], problem: 'group "ghost" does not exist' }),
    row({ position: 2 }),
    row({
      position: 3,
      rule: 'both-ways',
      direction: 'both',
      appliedTo: ['group:db'],
      peers: ['10.0.0.0/8'],
      layers: [
        { layer: 'OVN', state: 'Enforced', objects: ['fw-db-1'] },
        { layer: 'VPC SG', state: 'Enforced', objects: ['r006-sg-1'] },
      ],
    }),
  ],
  gateway: [
    { gateway: 'gw1', namespace: 'team-a', name: 'gw-allow', action: 'allow', direction: 'ingress', source: '1.2.3.4/32', protocol: 'tcp', port: 22, enabled: true, priority: 5, phase: 'Ready' },
    { gateway: 'gw2', namespace: 'team-a', name: 'gw-off', action: 'deny', direction: 'egress', protocol: 'any', enabled: false, priority: 1, phase: 'Ready' },
  ],
  problems: [{ policy: 'broken', reason: 'group "ghost" does not exist' }],
});

describe('FirewallPage', () => {
  beforeEach(() => {
    view = baseView();
    hookState = { view, loading: false, error: null, refetch };
    mockAccess.mockReturnValue([true, false]);
    navigate.mockClear();
    (setFirewallPolicySuspended as jest.Mock).mockClear();
    (deleteFirewallPolicy as jest.Mock).mockClear();
  });

  it('shows a rule enforced nowhere first, with a red None chip and its reason', () => {
    render(<FirewallPage />);
    const rows = screen.getAllByRole('row');
    const first = rows[1];
    expect(within(first).getByText('r-broken')).toBeInTheDocument();
    const none = within(first).getByText('None');
    expect(none.closest('.pf-v5-c-label')).toHaveClass('pf-m-red');
    expect(within(first).getByText(/peer group missing/)).toBeInTheDocument();
  });

  it('keeps the BFF order for the other rows and splits a both-way rule into two', () => {
    render(<FirewallPage />);
    const names = screen.getAllByRole('row').map((r) => r.textContent || '');
    const i1 = names.findIndex((t) => t.includes('allow-https'));
    const i2 = names.findIndex((t) => t.includes('both-ways'));
    expect(i1).toBeGreaterThan(0);
    expect(i2).toBeGreaterThan(i1);
    expect(names.filter((t) => t.includes('both-ways'))).toHaveLength(2);
  });

  it('puts peers in Source for in rules and Applied to in Source for out rules', () => {
    view.rows = [row({ rule: 'in-rule', direction: 'in', peers: ['10.1.0.0/16'], appliedTo: ['group:web'] }), row({ position: 2, rule: 'out-rule', direction: 'out', peers: ['10.2.0.0/16'], appliedTo: ['group:web'] })];
    view.problems = [];
    render(<FirewallPage />);
    const rows = screen.getAllByRole('row');
    const inRow = rows.find((r) => r.textContent?.includes('in-rule'))!;
    const outRow = rows.find((r) => r.textContent?.includes('out-rule'))!;
    expect(within(inRow).getByTestId('source')).toHaveTextContent('10.1.0.0/16');
    expect(within(inRow).getByTestId('destination')).toHaveTextContent('group:web');
    expect(within(outRow).getByTestId('source')).toHaveTextContent('group:web');
    expect(within(outRow).getByTestId('destination')).toHaveTextContent('10.2.0.0/16');
  });

  it('shows a danger banner naming the policy and the reason', () => {
    render(<FirewallPage />);
    const banner = screen.getByText(/Policy "broken"/).closest('.pf-v5-c-alert');
    expect(banner).toHaveClass('pf-m-danger');
    expect(within(banner as HTMLElement).getByText(/group "ghost" does not exist/)).toBeInTheDocument();
  });

  it('shows gateway rows with a Gateway chip, no actions, and marks an off firewall', () => {
    render(<FirewallPage />);
    const gwRow = screen.getAllByRole('row').find((r) => r.textContent?.includes('gw-allow'))!;
    expect(within(gwRow).getByText('Gateway')).toBeInTheDocument();
    expect(within(gwRow).queryByRole('button', { name: /Edit|Suspend|Delete/ })).toBeNull();
    const offRow = screen.getAllByRole('row').find((r) => r.textContent?.includes('gw-off'))!;
    expect(within(offRow).getByText('Gateway firewall off')).toBeInTheDocument();
  });

  it('says Enforced for a gateway rule only while the gateway is Ready', () => {
    view.gateway = [
      { gateway: 'gw1', namespace: 'team-a', name: 'gw-ready', action: 'allow', direction: 'ingress', protocol: 'any', enabled: true, priority: 1, phase: 'Ready' },
      { gateway: 'gw3', namespace: 'team-a', name: 'gw-starting', action: 'allow', direction: 'ingress', protocol: 'any', enabled: true, priority: 1, phase: 'Provisioning' },
      { gateway: 'gw4', namespace: 'team-a', name: 'gw-broken', action: 'allow', direction: 'egress', protocol: 'any', enabled: true, priority: 1, phase: 'Error' },
    ];
    render(<FirewallPage />);
    const find = (n: string) => screen.getAllByRole('row').find((r) => r.textContent?.includes(n))!;
    expect(within(find('gw-ready')).getByText('Enforced (ingress)')).toBeInTheDocument();
    for (const n of ['gw-starting', 'gw-broken']) {
      const r = find(n);
      expect(within(r).getByText('Configured, gateway not ready')).toBeInTheDocument();
      expect(within(r).queryByText(/^Enforced/)).toBeNull();
      // Grey is the PatternFly default, so it carries no colour class.
      const chip = within(r).getByText('Not ready').closest('.pf-v5-c-label');
      for (const c of ['pf-m-red', 'pf-m-blue', 'pf-m-green', 'pf-m-gold', 'pf-m-orange']) expect(chip).not.toHaveClass(c);
    }
  });

  it('lists gateway rows in the order given, not by priority', () => {
    render(<FirewallPage />);
    const text = screen.getAllByRole('row').map((r) => r.textContent || '');
    expect(text.findIndex((t) => t.includes('gw-allow'))).toBeLessThan(text.findIndex((t) => t.includes('gw-off')));
  });

  it('opens a side panel from a chip with state, reason and object names', () => {
    render(<FirewallPage />);
    const row2 = screen.getAllByRole('row').find((r) => r.textContent?.includes('allow-https'))!;
    fireEvent.click(within(row2).getByText('OVN'));
    const panel = screen.getByTestId('layer-panel');
    expect(within(panel).getByText('Enforced')).toBeInTheDocument();
    expect(within(panel).getByText('fw-web-abc')).toBeInTheDocument();
  });

  it('suspends a policy', async () => {
    render(<FirewallPage />);
    const row2 = screen.getAllByRole('row').find((r) => r.textContent?.includes('allow-https'))!;
    fireEvent.click(within(row2).getByRole('button', { name: 'Suspend' }));
    await waitFor(() => expect(setFirewallPolicySuspended).toHaveBeenCalledWith('web', true));
  });

  it('deletes a policy after confirmation', async () => {
    render(<FirewallPage />);
    const row2 = screen.getAllByRole('row').find((r) => r.textContent?.includes('allow-https'))!;
    fireEvent.click(within(row2).getByRole('button', { name: 'Delete' }));
    fireEvent.change(screen.getByRole('textbox'), { target: { value: 'web' } });
    fireEvent.click(screen.getAllByRole('button', { name: 'Delete' }).pop()!);
    await waitFor(() => expect(deleteFirewallPolicy).toHaveBeenCalledWith('web'));
  });

  it('shows suspended and disabled rules as neutral grey chips, not pinned or red', () => {
    view.rows = [
      row({ position: 1, rule: 'normal' }),
      row({ position: 2, policy: 'paused', rule: 'p-rule', suspended: true, layers: [{ layer: 'OVN', state: 'NotEnforceable', reason: 'policy is suspended' }] }),
      row({ position: 3, rule: 'off-rule', disabled: true, layers: [{ layer: 'OVN', state: 'NotEnforceable', reason: 'rule is disabled' }] }),
    ];
    view.problems = [];
    render(<FirewallPage />);
    const rows = screen.getAllByRole('row');
    expect(rows[1].textContent).toContain('normal');
    const paused = rows.find((r) => r.textContent?.includes('p-rule'))!;
    const chip = within(paused).getByText('Suspended').closest('.pf-v5-c-label');
    expect(chip).not.toHaveClass('pf-m-red');
    expect(within(paused).queryByText('None')).toBeNull();
    const off = rows.find((r) => r.textContent?.includes('off-rule'))!;
    expect(within(off).getByText('Off')).toBeInTheDocument();
    expect(within(off).queryByText('None')).toBeNull();
  });

  it('shows a rule with no status yet as a grey Pending chip, not pinned', () => {
    view.rows = [row({ position: 1, rule: 'steady' }), row({ position: 2, rule: 'fresh', layers: undefined })];
    view.problems = [];
    render(<FirewallPage />);
    const rows = screen.getAllByRole('row');
    expect(rows[1].textContent).toContain('steady');
    const fresh = rows.find((r) => r.textContent?.includes('fresh'))!;
    const chip = within(fresh).getByText('Pending', { selector: '.pf-v5-c-label__text' }).closest('.pf-v5-c-label');
    expect(chip).not.toHaveClass('pf-m-red');
    expect(within(fresh).getByText(/not reported this rule yet/)).toBeInTheDocument();
  });

  it('shows a rule that does not run as red None with its problem, pinned, whatever stale layers say', () => {
    view.rows = [
      row({ position: 1, rule: 'steady' }),
      row({
        position: 2,
        policy: 'newer',
        rule: 'loser',
        running: false,
        problem: 'category Application sequence 10 is already used by the older policy "web"',
        layers: [{ layer: 'OVN', state: 'Enforced', objects: ['fw-stale'] }],
      }),
    ];
    view.problems = [];
    render(<FirewallPage />);
    const first = screen.getAllByRole('row')[1];
    expect(first.textContent).toContain('loser');
    expect(within(first).queryByText('OVN')).toBeNull();
    expect(within(first).getByText('None').closest('.pf-v5-c-label')).toHaveClass('pf-m-red');
    expect(within(first).getByText(/already used by the older policy/, { selector: 'div' })).toBeInTheDocument();
    expect(within(first).getByText('Not enforced')).toBeInTheDocument();
    fireEvent.click(within(first).getByText('None'));
    const panel = screen.getByTestId('layer-panel');
    expect(within(panel).queryByText('fw-stale')).toBeNull();
    expect(within(panel).getByText(/already used by the older policy/)).toBeInTheDocument();
  });

  it('keeps the real chips of the older policy in a tie', () => {
    view.rows = [
      row({ position: 1, policy: 'older', rule: 'kept', problem: 'category Application sequence 10 is also used by the newer policy "newer", which is not enforced' }),
      row({ position: 2, rule: 'other' }),
    ];
    view.problems = [];
    render(<FirewallPage />);
    const first = screen.getAllByRole('row')[1];
    expect(first.textContent).toContain('kept');
    expect(within(first).getByText('OVN').closest('.pf-v5-c-label')).toHaveClass('pf-m-blue');
    expect(within(first).queryByText('None')).toBeNull();
    expect(within(first).getByText('Enforced')).toBeInTheDocument();
  });

  it('pins a default action that does not run, as red None', () => {
    view.rows = [
      row({ position: 1, rule: 'steady' }),
      row({ position: 2, policy: 'open', category: 'Default', rule: '', action: 'allow', layers: undefined, running: false, problem: 'appliedTo names the group "ghost", which does not exist' }),
    ];
    view.problems = [];
    render(<FirewallPage />);
    const first = screen.getAllByRole('row')[1];
    expect(first.textContent).toContain('Default action');
    expect(within(first).getByText('None').closest('.pf-v5-c-label')).toHaveClass('pf-m-red');
  });

  it('shows a requested layer that is not enforced as a red chip next to the enforced one, and says Partly enforced', () => {
    view.rows = [
      row({
        rule: 'half',
        layers: [
          { layer: 'OVN', state: 'Enforced', objects: ['fw-1'] },
          { layer: 'VPC SG', state: 'NotEnforceable', reason: 'no security group on network vlan250' },
        ],
      }),
    ];
    view.problems = [];
    render(<FirewallPage />);
    const r = screen.getAllByRole('row').find((x) => x.textContent?.includes('half'))!;
    expect(within(r).getByText('OVN').closest('.pf-v5-c-label')).toHaveClass('pf-m-blue');
    expect(within(r).getByText('VPC SG').closest('.pf-v5-c-label')).toHaveClass('pf-m-red');
    expect(within(r).getByText('Partly enforced')).toBeInTheDocument();
    expect(within(r).queryByText('None')).toBeNull();
    fireEvent.click(within(r).getByText('VPC SG'));
    const panel = screen.getByTestId('layer-panel');
    expect(within(panel).getByText('no security group on network vlan250')).toBeInTheDocument();
  });

  it('shows a requested layer still pending as an outlined grey chip, and says Partly enforced', () => {
    view.rows = [
      row({
        rule: 'waiting-sg',
        layers: [
          { layer: 'OVN', state: 'Enforced' },
          { layer: 'VPC SG', state: 'Pending' },
        ],
      }),
    ];
    view.problems = [];
    render(<FirewallPage />);
    const r = screen.getAllByRole('row').find((x) => x.textContent?.includes('waiting-sg'))!;
    const sg = within(r).getByText('VPC SG').closest('.pf-v5-c-label');
    expect(sg).toHaveClass('pf-m-outline');
    expect(sg).not.toHaveClass('pf-m-red');
    expect(sg).not.toHaveClass('pf-m-green');
    expect(within(r).getByText('Partly enforced')).toBeInTheDocument();
  });

  it('disables Create when create is denied but update is allowed', () => {
    mockAccess.mockImplementation(({ verb }: any) => [verb === 'update', false]);
    render(<FirewallPage />);
    expect(screen.getByRole('button', { name: 'Create policy' })).toBeDisabled();
    screen.getAllByRole('button', { name: 'Edit' }).forEach((b) => expect(b).toBeEnabled());
  });

  it('shows a disabled gateway rule with a grey Off chip instead of Gateway', () => {
    render(<FirewallPage />);
    const offRow = screen.getAllByRole('row').find((r) => r.textContent?.includes('gw-off'))!;
    expect(within(offRow).getByText('Off')).toBeInTheDocument();
    expect(within(offRow).queryByText('Gateway')).toBeNull();
    expect(within(offRow).getByText('Gateway firewall off')).toBeInTheDocument();
  });

  it('is read-only without update rights', () => {
    mockAccess.mockReturnValue([false, false]);
    render(<FirewallPage />);
    expect(screen.getByRole('button', { name: 'Create policy' })).toBeDisabled();
    for (const name of ['Edit', 'Suspend', 'Delete']) {
      screen.getAllByRole('button', { name }).forEach((b) => expect(b).toBeDisabled());
    }
  });

  it('navigates to the editor routes', () => {
    render(<FirewallPage />);
    fireEvent.click(screen.getByRole('button', { name: 'Create policy' }));
    expect(navigate).toHaveBeenCalledWith('/vpc-networking/firewall/policies/~new');
    fireEvent.click(screen.getAllByRole('button', { name: 'Edit' })[1]);
    expect(navigate).toHaveBeenCalledWith('/vpc-networking/firewall/policies/web/edit');
  });

  it('links to the raw OVN policies', () => {
    render(<FirewallPage />);
    expect(screen.getByText('Raw OVN policies').closest('a')).toHaveAttribute('href', '/vpc-networking/ovn-policies');
  });

  it('shows an empty state with Create', () => {
    hookState = { view: { rows: [], gateway: [], problems: [] }, loading: false, error: null, refetch };
    render(<FirewallPage />);
    expect(screen.getByText('No firewall policies')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Create policy' })).toBeEnabled();
  });
});
