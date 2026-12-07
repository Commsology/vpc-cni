import React from 'react';
import { render, screen } from '@testing-library/react';
import TraceResult from '../TraceResult';
import { TraceflowResult } from '../../api/types';

const hop = (over: Partial<TraceflowResult['hops'][number]>) => ({
  layer: 'vpc', kind: 'securityGroup', name: 'open', direction: 'out', decision: 'allow' as const,
  reason: 'security group open allows TCP 443', evidence: 'simulated', ...over,
});

const result = (over: Partial<TraceflowResult>): TraceflowResult => ({
  verdict: 'allowed', path: 'LocalNet VM to the internet', firstBlock: -1, vpcDataAt: '2026-10-27T12:34:56Z',
  hops: [hop({}), hop({ kind: 'guest', layer: 'guest', name: 'guest OS firewall', decision: 'not-checked', reason: 'not visible' })],
  ...over,
});

describe('TraceResult', () => {
  it('shows the verdict in words', () => {
    const { rerender } = render(<TraceResult result={result({})} />);
    expect(screen.getByText('Allowed')).toBeInTheDocument();
    rerender(<TraceResult result={result({ verdict: 'cannot-tell' })} />);
    expect(screen.getByText('Cannot tell')).toBeInTheDocument();
  });

  it('marks the first block with its reason', () => {
    const r = result({
      verdict: 'blocked', firstBlock: 1,
      hops: [hop({}), hop({ kind: 'networkACL', name: 'acl-x', decision: 'deny', rule: 'r3', reason: 'network ACL acl-x rule r3 denies TCP 443' })],
    });
    render(<TraceResult result={r} />);
    expect(screen.getByText('Blocked')).toBeInTheDocument();
    expect(screen.getByText('Stopped here: network ACL acl-x rule r3 denies TCP 443')).toBeInTheDocument();
    expect(document.querySelector('[data-first-block="true"]')).not.toBeNull();
  });

  it('tags every hop Simulated', () => {
    render(<TraceResult result={result({})} />);
    expect(screen.getAllByText('Simulated')).toHaveLength(2);
  });

  it('indents reply hops and shows a dash for not checked', () => {
    render(<TraceResult result={result({ hops: [hop({ direction: 'reply', reason: 'reply: allowed' }), hop({ decision: 'not-checked', reason: 'unknown' })] })} />);
    expect(document.querySelectorAll('[data-reply="true"]')).toHaveLength(1);
    expect(screen.getByLabelText('not checked')).toHaveTextContent('—');
  });

  it('says how old the VPC data is', () => {
    render(<TraceResult result={result({})} />);
    expect(screen.getByText(/^VPC data as of \d\d:\d\d:\d\d$/)).toBeInTheDocument();
  });
});
