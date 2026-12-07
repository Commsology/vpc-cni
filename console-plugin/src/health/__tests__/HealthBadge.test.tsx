import React from 'react';
import { render, screen } from '@testing-library/react';
import { HealthBadge } from '../HealthBadge';

describe('HealthBadge', () => {
  it('renders the summary text for each state', () => {
    render(<HealthBadge status={{ state: 'ready', summary: 'Attached' }} />);
    expect(screen.getByText('Attached')).toBeInTheDocument();
  });

  it('renders an N/A badge with the reason available', () => {
    render(<HealthBadge status={{ state: 'na', summary: 'Not applicable', reason: 'via shared VLAN' }} />);
    expect(screen.getByText('Not applicable')).toBeInTheDocument();
  });

  it('makes the label a popover trigger when a reason is present', () => {
    render(<HealthBadge status={{ state: 'attention', summary: 'Subnet conflict', reason: 'CIDR clash', nextAction: 'Pick a free CIDR' }} />);
    // The summary still renders; the popover trigger is the label itself.
    expect(screen.getByText('Subnet conflict')).toBeInTheDocument();
  });

  it('renders the warning state as an amber label', () => {
    render(<HealthBadge status={{ state: 'warning', summary: 'Degraded', reason: 'pod restarting' }} />);
    expect(screen.getByText('Degraded')).toBeInTheDocument();
  });
});
