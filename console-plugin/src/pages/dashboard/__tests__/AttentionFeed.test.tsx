import React from 'react';
import { render, screen } from '@testing-library/react';
import { AttentionFeed } from '../AttentionFeed';

describe('AttentionFeed', () => {
  it('shows the all-clear card when there are no items', () => {
    render(<AttentionFeed items={[]} />);
    expect(screen.getByText(/everything is healthy/i)).toBeInTheDocument();
  });

  it('lists each item name and its health summary', () => {
    render(<AttentionFeed items={[
      { id: 'a', kind: 'Network', name: 'localnet-2', href: '/vpc-networking/networks/localnet-2',
        health: { state: 'attention', summary: 'Needs attention', reason: 'VLAN failed' } },
    ]} />);
    expect(screen.getByText('localnet-2')).toBeInTheDocument();
    expect(screen.getByText('Needs attention')).toBeInTheDocument();
  });
});
