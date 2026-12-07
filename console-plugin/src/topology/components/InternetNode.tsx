import React, { memo } from 'react';
import { Handle, Position, NodeProps } from 'reactflow';
import { InternetData } from '../types';

/** Tier-0 anchor for all external connectivity (uplinks, FIPs, PARs). */
const InternetNode: React.FC<NodeProps<InternetData>> = () => (
  <div
    style={{
      background: 'rgba(28, 28, 35, 0.92)',
      border: '1.5px dashed #00bcd4',
      borderRadius: 22,
      padding: '6px 14px',
      width: '100%',
      height: '100%',
      boxSizing: 'border-box',
      display: 'flex',
      alignItems: 'center',
      justifyContent: 'center',
      gap: 8,
    }}
  >
    <svg width="18" height="18" viewBox="0 0 16 16" fill="none">
      <circle cx="8" cy="8" r="6.5" stroke="#00bcd4" strokeWidth="1.2" />
      <ellipse cx="8" cy="8" rx="3" ry="6.5" stroke="#00bcd4" strokeWidth="1" />
      <line x1="1.5" y1="8" x2="14.5" y2="8" stroke="#00bcd4" strokeWidth="1" />
    </svg>
    <span style={{ fontSize: 12, fontWeight: 700, color: '#e0e0e0' }}>Internet / VPC</span>
    <Handle type="source" position={Position.Bottom} style={{ visibility: 'hidden' }} />
  </div>
);

export default memo(InternetNode);
