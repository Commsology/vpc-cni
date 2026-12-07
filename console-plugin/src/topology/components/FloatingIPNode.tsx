import React, { memo } from 'react';
import { Handle, Position, NodeProps } from 'reactflow';
import { FloatingIPData } from '../types';

const FloatingIPNode: React.FC<NodeProps<FloatingIPData>> = ({ data, selected }) => {
  const address = data.address || '';
  const borderColor = selected ? '#73bcf7' : '#00bcd4';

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

      <span className="topology-badge topology-badge--fip">FIP</span>
      <span
        style={{
          fontFamily: "'RedHatMono', 'SFMono-Regular', monospace",
          fontSize: 12,
          fontWeight: 600,
          color: '#73bcf7',
        }}
      >
        {address}
      </span>
    </div>
  );
};

export default memo(FloatingIPNode);
