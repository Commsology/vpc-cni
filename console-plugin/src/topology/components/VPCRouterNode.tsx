import React, { memo } from 'react';
import { Handle, Position, NodeProps } from 'reactflow';
import { VPCRouterData } from '../types';

/** Synthetic VPC router pill: implicit inter-subnet routing. Its route table loads when it is opened. */
const VPCRouterNode: React.FC<NodeProps<VPCRouterData>> = ({ selected }) => (
  <div
    style={{
      background: 'rgba(28, 28, 35, 0.95)',
      border: `1.5px solid ${selected ? '#73bcf7' : '#607d8b'}`,
      borderRadius: 20,
      padding: '8px 16px',
      width: '100%',
      height: '100%',
      boxSizing: 'border-box',
      display: 'flex',
      flexDirection: 'column',
      justifyContent: 'center',
      gap: 2,
      boxShadow: selected ? '0 0 12px rgba(115, 188, 247, 0.5)' : 'none',
      cursor: 'pointer',
      textAlign: 'center',
    }}
  >
    <Handle type="target" position={Position.Top} style={{ visibility: 'hidden' }} />
    <span style={{ fontSize: 13, fontWeight: 700, color: '#f0f0f0' }}>VPC Router</span>
    <span style={{ fontSize: 10, color: '#8a8a8a' }}>implicit inter-subnet routing</span>
    <Handle type="source" position={Position.Bottom} style={{ visibility: 'hidden' }} />
  </div>
);

export default memo(VPCRouterNode);
