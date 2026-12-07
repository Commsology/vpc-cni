import React from 'react';
import { render, screen, fireEvent } from '@testing-library/react';
import '@testing-library/jest-dom';
import VMGroupNode from '../components/VMGroupNode';
import { NODE_TYPES, VMGroupData } from '../types';

// React Flow's <Handle> requires a zustand store from <ReactFlow>; mock it out
// so the component renders standalone.
jest.mock('reactflow', () => ({
  ...jest.requireActual('reactflow'),
  Handle: () => null,
}));

const baseData = (overrides: Partial<VMGroupData> = {}): VMGroupData => ({
  nodeType: NODE_TYPES.VM_GROUP,
  networkId: 'cudn1',
  total: 15,
  counts: { ready: 13, warning: 1, attention: 1 },
  expanded: false,
  page: 0,
  pageCount: 2,
  rollupState: 'attention',
  onPageChange: jest.fn(),
  ...overrides,
});

const renderNode = (data: VMGroupData) =>
  render(<VMGroupNode data={data} selected={false} {...({} as any)} />);

describe('VMGroupNode', () => {
  it('VMGroupNode shows counts per state, worst first', () => {
    const { container } = renderNode(baseData({ total: 9, pageCount: 1, counts: { na: 6, warning: 2, attention: 1 } }));
    expect(screen.getByText('9 VMs')).toBeInTheDocument();
    const words = Array.from(container.querySelectorAll('[data-testid="vm-group-count"]')).map((e) => e.textContent);
    expect(words).toEqual(['1 Blocked', '2 Warning', '6 Not checked']);
    expect(container.querySelectorAll('[data-testid="vm-group-count"] [data-testid="vm-group-dot"]')).toHaveLength(3);
    expect(screen.queryByText(/OK/)).not.toBeInTheDocument();
  });

  it('collapsed: says Click to show all, and shows no pager', () => {
    renderNode(baseData());
    expect(screen.getByText('Click to show all')).toBeInTheDocument();
    expect(screen.queryByLabelText('Next page')).not.toBeInTheDocument();
  });

  it('expanded: says Click to hide', () => {
    renderNode(baseData({ expanded: true }));
    expect(screen.getByText('Click to hide')).toBeInTheDocument();
  });

  it('expanded: pager reports the page and advances via onPageChange', () => {
    const data = baseData({ expanded: true });
    renderNode(data);
    expect(screen.getByText('1–12 of 15')).toBeInTheDocument();
    fireEvent.click(screen.getByLabelText('Next page'));
    expect(data.onPageChange).toHaveBeenCalledWith('cudn1', 1);
  });

  it('expanded on the last page: previous works, next is disabled', () => {
    const data = baseData({ expanded: true, page: 1 });
    renderNode(data);
    expect(screen.getByText('13–15 of 15')).toBeInTheDocument();
    expect(screen.getByLabelText('Next page')).toBeDisabled();
    fireEvent.click(screen.getByLabelText('Previous page'));
    expect(data.onPageChange).toHaveBeenCalledWith('cudn1', 0);
  });
});
