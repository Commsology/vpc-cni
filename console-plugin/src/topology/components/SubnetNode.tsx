import React, { memo } from 'react';
import { Handle, Position, NodeProps } from 'reactflow';
import { SubnetNodeData } from '../types';
import { TOPOLOGY_STATE_HEX } from '../../health/topologyHealth';

/** 280px VPC subnet card: name, CIDR, PGW + network ACL strip. */
const SubnetNode: React.FC<NodeProps<SubnetNodeData>> = ({ data, selected }) => {
  const borderColor = selected ? '#73bcf7' : '#4a6785';
  const dotColor = TOPOLOGY_STATE_HEX[data.rollupState];

  return (
    <div
      style={{
        background: 'rgba(28, 28, 35, 0.92)',
        border: `1.5px solid ${borderColor}`,
        borderRadius: 8,
        padding: '8px 10px',
        width: '100%',
        height: '100%',
        boxSizing: 'border-box',
        display: 'flex',
        flexDirection: 'column',
        gap: 4,
        boxShadow: selected ? '0 0 12px rgba(115, 188, 247, 0.5)' : 'none',
        cursor: 'pointer',
      }}
    >
      <Handle type="target" position={Position.Top} style={{ visibility: 'hidden' }} />

      <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
        <span
          style={{ fontSize: 13, fontWeight: 700, color: '#f0f0f0', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', flex: 1 }}
          title={data.name}
        >
          {data.name}
        </span>
        <span className="topology-badge topology-badge--subnet">VPC SUBNET</span>
        <span style={{ display: 'inline-block', width: 10, height: 10, borderRadius: '50%', backgroundColor: dotColor, flexShrink: 0 }} />
      </div>

      <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
        {data.cidr && (
          <span style={{ fontFamily: "'RedHatMono', 'SFMono-Regular', monospace", fontSize: 12, fontWeight: 600, color: '#e0e0e0' }}>
            {data.cidr}
          </span>
        )}
      </div>

      <div style={{ marginTop: 'auto', paddingTop: 4, borderTop: '1px solid rgba(255,255,255,0.1)', fontSize: 11, display: 'flex', gap: 6, alignItems: 'center' }}>
        {data.publicGatewayId ? (
          <span title={data.publicGatewayName || data.publicGatewayId} style={{ color: '#3e8635', fontWeight: 700 }}>
            PGW &#10003;
          </span>
        ) : data.publicGatewayId === '' ? (
          <span style={{ color: '#666' }}>no PGW</span>
        ) : null}
        <span style={{ color: '#a0a0a0' }}>
          {data.networkAclName ? `ACL ${data.networkAclName}` : ''}
        </span>
      </div>

      <Handle type="source" position={Position.Bottom} style={{ visibility: 'hidden' }} />
    </div>
  );
};

export default memo(SubnetNode);
