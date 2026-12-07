import React, { memo } from 'react';
import { Handle, Position, NodeProps } from 'reactflow';
import { TIER, VMGroupData } from '../types';
import { pathStateHealth, TOPOLOGY_STATE_HEX, TOPOLOGY_STATE_ORDER } from '../../health/topologyHealth';

/**
 * Collapsed/expanded header bar for a network's VM group. Clicking the node
 * toggles expansion (handled by the viewer's onNodeClick); only the pager
 * buttons are interactive here and stop propagation so paging never toggles.
 */
const VMGroupNode: React.FC<NodeProps<VMGroupData>> = ({ data, selected }) => {
  const { total, counts, expanded, page, pageCount, rollupState, networkId, onPageChange } = data;
  const borderColor = selected ? '#73bcf7' : TOPOLOGY_STATE_HEX[rollupState];
  const first = page * TIER.vmPageSize + 1;
  const last = Math.min((page + 1) * TIER.vmPageSize, total);

  // One dot and "count Word" per state with at least one VM, worst first.
  const stateCounts = TOPOLOGY_STATE_ORDER.filter((state) => (counts[state] ?? 0) > 0).map((state) => (
    <span key={state} data-testid="vm-group-count" style={{ display: 'inline-flex', alignItems: 'center', gap: 4, fontSize: 10, color: '#e0e0e0' }}>
      <span
        data-testid="vm-group-dot"
        style={{ display: 'inline-block', width: 8, height: 8, borderRadius: '50%', backgroundColor: TOPOLOGY_STATE_HEX[state] }}
      />
      {counts[state]} {pathStateHealth(state).summary}
    </span>
  ));

  const pagerButton = (label: string, glyph: string, disabled: boolean, nextPage: number) => (
    <button
      aria-label={label}
      disabled={disabled}
      onClick={(e) => {
        e.stopPropagation();
        onPageChange(networkId, nextPage);
      }}
      style={{
        background: 'transparent',
        border: '1px solid #555',
        borderRadius: 3,
        color: disabled ? '#555' : '#e0e0e0',
        cursor: disabled ? 'default' : 'pointer',
        fontSize: 11,
        lineHeight: 1,
        padding: '2px 6px',
      }}
    >
      {glyph}
    </button>
  );

  return (
    <div
      style={{
        background: 'rgba(28, 28, 35, 0.92)',
        border: `1.5px solid ${borderColor}`,
        borderRadius: 6,
        padding: '6px 10px',
        width: '100%',
        height: '100%',
        boxSizing: 'border-box',
        display: 'flex',
        alignItems: 'center',
        gap: 8,
        boxShadow: selected ? '0 0 10px rgba(115, 188, 247, 0.5)' : 'none',
        cursor: 'pointer',
      }}
    >
      <Handle type="target" position={Position.Top} style={{ visibility: 'hidden' }} />

      <span style={{ fontSize: 11, color: '#8a8a8a' }}>{expanded ? '▾' : '▸'}</span>
      <span style={{ display: 'flex', flexDirection: 'column', gap: 2, minWidth: 0 }}>
        <span style={{ display: 'flex', alignItems: 'center', gap: 8, flexWrap: 'wrap' }}>
          <span style={{ fontSize: 12, fontWeight: 700, color: '#f0f0f0' }}>{total} VMs</span>
          {stateCounts}
        </span>
        <span style={{ fontSize: 10, color: '#8a8a8a' }}>{expanded ? 'Click to hide' : 'Click to show all'}</span>
      </span>

      {expanded && pageCount > 1 && (
        <span style={{ marginLeft: 'auto', display: 'flex', alignItems: 'center', gap: 6 }}>
          {pagerButton('Previous page', '‹', page === 0, page - 1)}
          <span style={{ fontSize: 10, color: '#8a8a8a' }}>
            {first}&ndash;{last} of {total}
          </span>
          {pagerButton('Next page', '›', page >= pageCount - 1, page + 1)}
        </span>
      )}
    </div>
  );
};

export default memo(VMGroupNode);
