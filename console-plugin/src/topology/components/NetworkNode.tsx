import React, { memo } from 'react';
import { Handle, Position, NodeProps } from 'reactflow';
import { NetworkNodeData } from '../types';
import { pathStateHealth, TOPOLOGY_STATE_HEX } from '../../health/topologyHealth';

const MANAGEMENT_WORDS: Partial<Record<NetworkNodeData['management'], string>> = {
  managed: 'Managed by this tool',
  'managed-adopted': 'Managed (adopted subnet)',
  'not-managed': 'Not managed by this tool',
};

const POD_TEXT = "Traffic leaves through the cluster's own network. This tool does not check it.";

const BADGE_CLASS: Record<NetworkNodeData['typeLabel'], string> = {
  LocalNet: 'localnet',
  'Layer 2': 'layer2',
  Pod: 'pod',
  Other: 'other',
};

/** The LocalNet line under the VLAN: where the VPC subnet was found, or why it was not. */
function localnetSubnetLine(d: NetworkNodeData): { text: string; muted?: boolean } | null {
  const managed = d.management === 'managed' || d.management === 'managed-adopted';
  if (managed && !d.provisioned) return { text: 'subnet pending', muted: true };
  switch (d.subnetSource) {
    case 'seen-through-vms':
      return { text: [d.cidr, 'seen through VM interfaces'].filter(Boolean).join(' · ') };
    case 'several':
      return { text: 'several VPC subnets' };
    case 'not-found':
      return { text: 'VPC subnet not found' };
    case 'no-vms':
      return { text: 'VPC subnet unknown: no VMs on this network' };
    default:
      return d.cidr ? { text: d.cidr } : null;
  }
}

/** The lines between the name and the management strip, by network type. */
function detailLines(d: NetworkNodeData): { text: string; muted?: boolean }[] {
  switch (d.typeLabel) {
    case 'LocalNet': {
      const vlan = [d.vlan ? `VLAN ${d.vlan}` : 'no VLAN', d.subnetName ? `VPC subnet ${d.subnetName}` : '']
        .filter(Boolean)
        .join(' · ');
      const subnet = localnetSubnetLine(d);
      return subnet ? [{ text: vlan }, subnet] : [{ text: vlan }];
    }
    case 'Layer 2':
      return [
        { text: 'No VPC side' },
        ...(d.cidr ? [{ text: d.cidr }] : []),
        { text: d.gatewayName ? `gateway ${d.gatewayName}` : 'no gateway' },
      ];
    case 'Pod':
      return [{ text: POD_TEXT }];
    default:
      return [];
  }
}

/**
 * 280px network card: name, network type badge and health dot; the type's
 * facts (VLAN and VPC subnet, Layer 2 gateway, or the pod network note); then
 * whether this tool manages it and its VM count. A network this tool does not
 * manage has no VPC side to judge, so it shows no health dot.
 */
const NetworkNode: React.FC<NodeProps<NetworkNodeData>> = ({ data, selected }) => {
  const notManaged = data.management === 'not-managed';
  const managed = data.management === 'managed' || data.management === 'managed-adopted';
  const secondary = managed && !data.provisioned;
  const borderColor = selected ? '#73bcf7' : notManaged ? '#555' : '#4a6785';
  const dotColor = TOPOLOGY_STATE_HEX[data.rollupState];
  // Management words belong to a LocalNet only; Layer 2 and the pod network have no VPC side to manage.
  const management = data.typeLabel === 'LocalNet' ? MANAGEMENT_WORDS[data.management] : undefined;
  const lines = detailLines(data);
  // The pod note is the only line allowed to wrap; every other line is one line with ellipsis.
  const wraps = data.typeLabel === 'Pod';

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
        gap: 3,
        boxShadow: selected ? '0 0 12px rgba(115, 188, 247, 0.5)' : 'none',
        cursor: 'pointer',
        opacity: secondary ? 0.75 : 1,
      }}
    >
      <Handle type="target" position={Position.Top} style={{ visibility: 'hidden' }} />

      {/* Header: name + type + uplink marker + health dot */}
      <div style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
        <span
          style={{
            fontSize: 13,
            fontWeight: 700,
            color: '#f0f0f0',
            overflow: 'hidden',
            textOverflow: 'ellipsis',
            whiteSpace: 'nowrap',
            flex: 1,
          }}
          title={data.name}
        >
          {data.isUplink ? '↑ ' : ''}
          {data.name}
        </span>
        <span className={`topology-badge topology-badge--type topology-badge--${BADGE_CLASS[data.typeLabel]}`}>
          {data.typeLabel}
        </span>
        {!notManaged && (
          <span
            data-testid="network-health-dot"
            title={pathStateHealth(data.rollupState).summary}
            aria-label={`Health: ${pathStateHealth(data.rollupState).summary}`}
            style={{
              display: 'inline-block',
              width: 10,
              height: 10,
              borderRadius: '50%',
              backgroundColor: dotColor,
              flexShrink: 0,
            }}
          />
        )}
      </div>

      {lines.map((line, i) => (
        <span
          key={i}
          title={line.text}
          style={{
            fontSize: 11,
            lineHeight: '14px',
            color: line.muted ? '#666' : '#b0b0b0',
            fontStyle: line.muted ? 'italic' : undefined,
            ...(wraps ? {} : { overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' }),
          }}
        >
          {line.text}
        </span>
      ))}

      {data.services && (
        <div style={{ display: 'flex', gap: 6, fontSize: 11 }}>
          {([['dhcp', 'DHCP', data.services.dhcp], ['dns', 'DNS', data.services.dns]] as const).map(([id, label, state]) => (
            <span
              key={id}
              data-testid={`network-badge-${id}`}
              className={`topology-badge topology-badge--service topology-badge--service-${state}`}
              title={`${label} is ${state} on this network (set by the gateway)`}
            >
              {label} {state}
            </span>
          ))}
        </div>
      )}

      {/* Management and VM count strip */}
      {(management || data.vmCount > 0) && (
        <div style={{ marginTop: 'auto', paddingTop: 3, borderTop: '1px solid rgba(255,255,255,0.1)', fontSize: 11, display: 'flex', gap: 6, flexWrap: 'wrap' }}>
          {management && <span style={{ color: '#a0a0a0' }}>{management}</span>}
          {data.vmCount > 0 && (
            <span style={{ color: '#a0a0a0' }}>
              {data.vmCount} VM{data.vmCount === 1 ? '' : 's'}
            </span>
          )}
        </div>
      )}

      <Handle type="source" position={Position.Bottom} style={{ visibility: 'hidden' }} />
    </div>
  );
};

export default memo(NetworkNode);
