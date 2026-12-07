import React, { memo } from 'react';
import { Handle, Position, NodeProps } from 'reactflow';
import { LoadBalancerData } from '../types';

const STATE_COLOR: Record<string, string> = {
  ready: '#3e8635',
  attention: '#c9190b',
  warning: '#f0ab00',
};

const LoadBalancerNode: React.FC<NodeProps<LoadBalancerData>> = ({ data, selected }) => {
  const borderColor = selected ? '#73bcf7' : STATE_COLOR[data.state] || '#8a8d90';
  return (
    <div
      style={{
        background: 'rgba(28, 28, 35, 0.92)',
        border: `1.5px solid ${borderColor}`,
        borderRadius: 16,
        padding: '4px 12px',
        width: '100%',
        height: '100%',
        boxSizing: 'border-box',
        display: 'flex',
        alignItems: 'center',
        gap: 6,
        boxShadow: selected ? '0 0 10px rgba(115, 188, 247, 0.5)' : 'none',
        cursor: 'pointer',
      }}
      title={data.address ? `${data.name} (${data.address})` : data.name}
    >
      <Handle type="target" position={Position.Top} style={{ visibility: 'hidden' }} />
      <Handle type="source" position={Position.Bottom} style={{ visibility: 'hidden' }} />
      <span className="topology-badge topology-badge--fip">LB</span>
      <span style={{ fontSize: 12, fontWeight: 600, color: '#e0e0e0', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }}>
        {data.name}
      </span>
      <span style={{ fontSize: 11, color: '#8a8d90' }}>{`${data.memberCount} VMs`}</span>
    </div>
  );
};

export default memo(LoadBalancerNode);
