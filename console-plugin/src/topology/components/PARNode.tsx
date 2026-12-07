import React, { memo } from 'react';
import { Handle, Position, NodeProps } from 'reactflow';
import { PARData } from '../types';

const PARNode: React.FC<NodeProps<PARData>> = ({ data, selected }) => {
  const cidr = data.cidr || '';
  const borderColor = selected ? '#73bcf7' : '#ff9800';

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
    >
      <Handle type="source" position={Position.Bottom} id="gw-out" style={{ visibility: 'hidden' }} />

      <span
        style={{
          display: 'inline-block',
          fontSize: 9,
          fontWeight: 700,
          textTransform: 'uppercase',
          letterSpacing: '0.05em',
          padding: '1px 5px',
          borderRadius: 3,
          color: '#fff',
          background: '#ff9800',
        }}
      >
        PAR
      </span>
      <span
        style={{
          fontFamily: "'RedHatMono', 'SFMono-Regular', monospace",
          fontSize: 12,
          fontWeight: 600,
          color: '#e0e0e0',
        }}
      >
        {cidr}
      </span>
    </div>
  );
};

export default memo(PARNode);
