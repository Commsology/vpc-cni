import React, { memo } from 'react';
import { Handle, Position, NodeProps } from 'reactflow';
import { GatewayData } from '../types';
import { pathStateHealth, TOPOLOGY_STATE_HEX } from '../../health/topologyHealth';

const GatewayNode: React.FC<NodeProps<GatewayData>> = ({ data, selected }) => {
  const name = data.name || '';
  const mode = data.mode || 'Router';
  const isGateway = mode === 'Gateway';

  const borderColor = selected ? '#73bcf7' : '#ff5722';
  const h = pathStateHealth(data.state);
  const dotColor = TOPOLOGY_STATE_HEX[h.state];

  return (
    <div
      style={{
        background: 'rgba(28, 28, 35, 0.92)',
        border: `2px solid ${borderColor}`,
        borderRadius: 8,
        padding: '6px 10px',
        width: '100%',
        height: '100%',
        boxSizing: 'border-box',
        display: 'flex',
        flexDirection: 'column',
        gap: 4,
        boxShadow: selected ? '0 0 12px rgba(115, 188, 247, 0.5)' : 'none',
        cursor: 'pointer',
        opacity: data.held ? 0.55 : 1,
      }}
    >
      {/* Top handles for FIP/PAR connections */}
      <Handle type="target" position={Position.Top} id="ext-in" style={{ visibility: 'hidden' }} />

      {/* Header: name + mode badge */}
      <div style={{ display: 'flex', alignItems: 'center', gap: 5, borderBottom: '1px solid rgba(255,255,255,0.1)', paddingBottom: 4 }}>
        {/* Router icon */}
        <svg width="16" height="16" viewBox="0 0 16 16" fill="none">
          <circle cx="8" cy="8" r="6" stroke="#ff5722" strokeWidth="1.5" />
          <line x1="8" y1="2" x2="8" y2="14" stroke="#ff5722" strokeWidth="1" />
          <line x1="2" y1="8" x2="14" y2="8" stroke="#ff5722" strokeWidth="1" />
        </svg>

        <span
          style={{
            fontSize: 12,
            fontWeight: 700,
            color: '#f0f0f0',
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            whiteSpace: 'nowrap',
            flex: 1,
          }}
          title={name}
        >
          {name}
        </span>

        {data.held && <span style={{ fontSize: 10, fontWeight: 700, color: '#d2d2d2' }}>{`Held (${data.held})`}</span>}
        <span className={`topology-badge topology-badge--${isGateway ? 'gateway' : 'router'}`}>
          {mode}
        </span>
      </div>

      {/* Uplink info (Gateway mode only) */}
      {isGateway && data.uplinkNetwork && (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
          <span style={{ fontSize: 9, fontWeight: 700, color: '#8a8a8a', textTransform: 'uppercase', letterSpacing: '0.06em' }}>
            Uplink
          </span>
          <span style={{ fontSize: 11, color: '#e0e0e0' }}>{data.uplinkNetwork}</span>
        </div>
      )}

      {/* Networks list */}
      {data.networks.length > 0 && (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
          <span style={{ fontSize: 9, fontWeight: 700, color: '#8a8a8a', textTransform: 'uppercase', letterSpacing: '0.06em' }}>
            Networks ({data.networks.length})
          </span>
          {data.networks.slice(0, 3).map((net, i) => (
            <div key={i} style={{ display: 'flex', gap: 6, alignItems: 'center' }}>
              <span style={{ fontSize: 10, color: '#b0b0b0', overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }} title={net.name}>
                {net.name === data.uplinkNetwork ? '\u2191 ' : ''}{net.name}
              </span>
            </div>
          ))}
          {data.networks.length > 3 && (
            <span style={{ fontSize: 10, color: '#8a8a8a' }}>+{data.networks.length - 3} more</span>
          )}
        </div>
      )}

      {/* Router pods of a high availability gateway; the active one carries the traffic */}
      {data.ha && (
        <div style={{ display: 'flex', flexDirection: 'column', gap: 1 }}>
          {data.ha.members.map((m) => {
            const active = m.role === 'Active';
            const color = m.role === 'Down' ? '#c9190b' : active ? '#3e8635' : '#b0b0b0';
            return (
              <div
                key={m.index}
                data-testid="gateway-pod"
                data-carries-traffic={active ? 'true' : 'false'}
                style={{ fontSize: 10, color, overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap', fontWeight: active ? 700 : 400 }}
              >
                {`${active ? '\u25B6 ' : ''}${m.role}${m.nodeName ? ` on ${m.nodeName}` : ''}`}
              </div>
            );
          })}
          {!data.ha.standbyReady && <span style={{ fontSize: 10, fontWeight: 700, color: '#f0ab00' }}>No standby</span>}
        </div>
      )}

      {/* Footer: health */}
      <div style={{ display: 'flex', alignItems: 'center', gap: 4, marginTop: 'auto', paddingTop: 2, borderTop: '1px solid rgba(255,255,255,0.1)' }}>
        <span style={{ marginLeft: 'auto', fontSize: 9, color: dotColor }}>{h.summary}</span>
      </div>

      {/* Bottom handles for subnet wire connections */}
      <Handle type="source" position={Position.Bottom} id="wire-out" style={{ visibility: 'hidden' }} />
    </div>
  );
};

export default memo(GatewayNode);
