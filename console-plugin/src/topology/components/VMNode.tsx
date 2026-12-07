import React, { memo } from 'react';
import { Handle, Position, NodeProps } from 'reactflow';
import { VirtualMachineIcon } from '@patternfly/react-icons';
import { VMLineData, VMNodeData } from '../types';
import { pathStateHealth, TOPOLOGY_STATE_HEX } from '../../health/topologyHealth';
import { HealthState } from '../../health/types';

const oneLine: React.CSSProperties = { overflow: 'hidden', textOverflow: 'ellipsis', whiteSpace: 'nowrap' };

const Dot: React.FC<{ state: HealthState; size: number; testId: string }> = ({ state, size, testId }) => (
  <span
    data-testid={testId}
    title={pathStateHealth(state).summary}
    style={{
      display: 'inline-block',
      width: size,
      height: size,
      borderRadius: '50%',
      backgroundColor: TOPOLOGY_STATE_HEX[state],
      flexShrink: 0,
    }}
  />
);

/** "Out" or "In", a dot for the state (none for `none`), and the server's text on one line. */
const Line: React.FC<{ label: 'Out' | 'In'; line: VMLineData }> = ({ label, line }) => (
  <div data-testid={`vm-line-${label.toLowerCase()}`} style={{ display: 'flex', alignItems: 'center', gap: 4, fontSize: 10 }}>
    <span style={{ color: '#8a8a8a', width: 20, flexShrink: 0 }}>{label}</span>
    {line.state !== 'none' && <Dot state={line.state} size={7} testId="vm-line-dot" />}
    <span title={line.text} style={{ ...oneLine, color: '#c8c8c8', flex: 1, minWidth: 0 }}>
      {line.text}
    </span>
  </div>
);

/** VM card: the VM tag, name and state word, the namespace, then how the VM gets out and in. */
const VMNode: React.FC<NodeProps<VMNodeData>> = ({ data, selected }) => {
  const borderColor = selected ? '#73bcf7' : '#9900cc';

  return (
    <div
      style={{
        background: 'rgba(28, 28, 35, 0.92)',
        border: `1.5px solid ${borderColor}`,
        borderRadius: 6,
        padding: '5px 8px',
        width: '100%',
        height: '100%',
        boxSizing: 'border-box',
        display: 'flex',
        flexDirection: 'column',
        gap: 2,
        boxShadow: selected ? '0 0 10px rgba(115, 188, 247, 0.5)' : 'none',
        cursor: 'pointer',
        opacity: data.stopped ? 0.7 : 1,
      }}
    >
      <Handle type="target" position={Position.Top} id="wire-in" style={{ visibility: 'hidden' }} />

      <div style={{ display: 'flex', alignItems: 'center', gap: 4 }}>
        <VirtualMachineIcon style={{ color: '#c58fdb', width: 11, height: 11, flexShrink: 0 }} />
        <span className="topology-badge topology-badge--vm">VM</span>
        <span
          style={{ ...oneLine, fontSize: 11, fontWeight: 600, color: '#e0e0e0', flex: 1, minWidth: 0 }}
          title={`${data.namespace}/${data.name}`}
        >
          {data.name}
        </span>
        {data.state !== 'none' && <Dot state={data.state} size={8} testId="vm-state-dot" />}
        <span style={{ fontSize: 10, color: '#c8c8c8', flexShrink: 0 }}>{data.stateWord}</span>
      </div>
      <span style={{ ...oneLine, fontSize: 9, color: '#8a8a8a' }}>{data.namespace}</span>
      <Line label="Out" line={data.out} />
      <Line label="In" line={data.in} />
    </div>
  );
};

export default memo(VMNode);
