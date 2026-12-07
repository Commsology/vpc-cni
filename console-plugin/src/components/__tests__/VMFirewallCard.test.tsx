import React from 'react';
import { render, screen, within, fireEvent } from '@testing-library/react';
import '@testing-library/jest-dom';
import { MemoryRouter } from 'react-router-dom-v5-compat';
import VMFirewallCard from '../VMFirewallCard';
import { FirewallEffective, FirewallRuleRow } from '../../api/types';

const mockUse = jest.fn();
jest.mock('../../api/hooks', () => ({
  useFirewallEffective: (...a: unknown[]) => mockUse(...a),
}));

const row = (over: Partial<FirewallRuleRow>): FirewallRuleRow => ({
  position: 1,
  category: 'Application',
  policy: 'web-pol',
  sequence: 10,
  rule: 'r1',
  appliedTo: ['web'],
  direction: 'in',
  action: 'allow',
  peers: ['group:app'],
  services: ['TCP 443'],
  disabled: false,
  suspended: false,
  running: true,
  layers: [{ layer: 'OVN', state: 'Enforced' }],
  ...over,
});

const renderCard = () =>
  render(
    <MemoryRouter>
      <VMFirewallCard namespace="ns" vm="vm1" />
    </MemoryRouter>,
  );

const ok = (e: FirewallEffective) => mockUse.mockReturnValue({ effective: e, loading: false, error: null, refetch: jest.fn() });

describe('VMFirewallCard', () => {
  it('asks for the VM in its namespace', () => {
    ok({ groups: ['web'], in: [], out: [] });
    renderCard();
    expect(mockUse).toHaveBeenCalledWith('ns', 'vm1');
  });

  it('lists group chips linking to the groups page', () => {
    ok({ groups: ['web', 'db'], in: [row({})], out: [] });
    renderCard();
    expect(screen.getByRole('link', { name: 'web' })).toHaveAttribute('href', '/vpc-networking/firewall-groups');
    expect(screen.getByRole('link', { name: 'db' })).toBeInTheDocument();
  });

  it('shows rules in order for each direction', () => {
    ok({
      groups: ['web'],
      in: [row({ position: 2, rule: 'first-in' }), row({ position: 5, rule: 'second-in' })],
      out: [row({ position: 3, direction: 'out', rule: 'only-out', action: 'deny' })],
    });
    renderCard();
    const inTable = screen.getByRole('grid', { name: 'Inbound firewall rules' });
    const cells = within(inTable).getAllByTestId('rule-name').map((c) => c.textContent);
    expect(cells).toEqual(['first-in', 'second-in']);
    const outTable = screen.getByRole('grid', { name: 'Outbound firewall rules' });
    expect(within(outTable).getByText('only-out')).toBeInTheDocument();
    expect(within(outTable).getByText('deny')).toBeInTheDocument();
    expect(within(inTable).getAllByText('OVN').length).toBeGreaterThan(0);
  });

  it('says so when the VM is in no group', () => {
    ok({ groups: [], in: [], out: [] });
    renderCard();
    expect(screen.getByText('No firewall rules apply to this VM')).toBeInTheDocument();
  });

  it('shows an inline warning when the BFF fails', () => {
    mockUse.mockReturnValue({ effective: null, loading: false, error: { message: 'boom' }, refetch: jest.fn() });
    renderCard();
    expect(screen.getByText('Could not load firewall rules')).toBeInTheDocument();
    expect(screen.getByText('boom')).toBeInTheDocument();
  });

  it('opens the layer panel with the reason when a chip is clicked', () => {
    ok({
      groups: ['web'],
      in: [row({ layers: [{ layer: 'VPC SG', state: 'NotEnforceable', reason: 'no security group on this network' }] })],
      out: [],
    });
    renderCard();
    fireEvent.click(screen.getByText('None'));
    const panel = screen.getByTestId('layer-panel');
    expect(within(panel).getByText('web-pol / r1')).toBeInTheDocument();
    expect(within(panel).getByText('no security group on this network')).toBeInTheDocument();
  });

  it('shows a dash and no chips for a default-action row', () => {
    ok({ groups: ['web'], in: [row({ rule: '', layers: [{ layer: 'OVN', state: 'Enforced' }] })], out: [] });
    renderCard();
    const inTable = screen.getByRole('grid', { name: 'Inbound firewall rules' });
    expect(within(inTable).getByText('—')).toBeInTheDocument();
    expect(within(inTable).queryByText('OVN')).not.toBeInTheDocument();
  });

  it('shows a rule that does not run as red None with its problem, not its stale layers', () => {
    ok({
      groups: ['web'],
      in: [row({ running: false, problem: 'group "ghost" does not exist', layers: [{ layer: 'OVN', state: 'Enforced' }] })],
      out: [],
    });
    renderCard();
    const inTable = screen.getByRole('grid', { name: 'Inbound firewall rules' });
    expect(within(inTable).queryByText('OVN')).toBeNull();
    expect(within(inTable).getByText('None').closest('.pf-v5-c-label')).toHaveClass('pf-m-red');
    expect(within(inTable).getByText(/ghost/)).toBeInTheDocument();
  });

  it('shows a requested layer that is not enforced as a red chip next to the enforced one', () => {
    ok({
      groups: ['web'],
      in: [
        row({
          layers: [
            { layer: 'OVN', state: 'Enforced' },
            { layer: 'VPC SG', state: 'NotEnforceable', reason: 'no security group on this network' },
          ],
        }),
      ],
      out: [],
    });
    renderCard();
    const inTable = screen.getByRole('grid', { name: 'Inbound firewall rules' });
    expect(within(inTable).getByText('OVN').closest('.pf-v5-c-label')).toHaveClass('pf-m-blue');
    expect(within(inTable).getByText('VPC SG').closest('.pf-v5-c-label')).toHaveClass('pf-m-red');
    fireEvent.click(within(inTable).getByText('VPC SG'));
    expect(within(screen.getByTestId('layer-panel')).getByText('no security group on this network')).toBeInTheDocument();
  });

  it('shows a spinner while loading', () => {
    mockUse.mockReturnValue({ effective: null, loading: true, error: null, refetch: jest.fn() });
    renderCard();
    expect(screen.getByRole('progressbar')).toBeInTheDocument();
  });
});
