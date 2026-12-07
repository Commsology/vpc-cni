import { mergeVLANAttachments } from '../vlanAttachments';
import { NetworkDefinition, VLANAttachmentResource } from '../../api/types';

const ln = (over: Partial<NetworkDefinition>): NetworkDefinition =>
  ({ name: 'demo-localnet', topology: 'LocalNet', vlan_id: '201', vlan_attachments: 'node1:att-a', ...over } as NetworkDefinition);

describe('mergeVLANAttachments', () => {
  it('synthesizes a row for a LocalNet CUDN attachment that has no CR', () => {
    const merged = mergeVLANAttachments([], [ln({})]);
    expect(merged).toHaveLength(1);
    expect(merged[0].spec?.nodeName).toBe('node1');
    expect(merged[0].spec?.vlanID).toBe(201);
    expect(merged[0].spec?.subnetRef).toBe('demo-localnet');
    expect(merged[0].metadata?.labels?.['vpc.rovs.ibm.com/network']).toBe('demo-localnet');
    expect(merged[0].status?.attachmentStatus).toBe('attached');
    expect(merged[0].status?.syncStatus).toBe('Synced');
  });

  it('does not duplicate an attachment already backed by a CR (CR wins)', () => {
    const cr = [{ spec: { nodeName: 'node1', vlanID: 201, bmServerID: 'x', subnetRef: 'demo-localnet' } } as VLANAttachmentResource];
    const merged = mergeVLANAttachments(cr, [ln({})]);
    expect(merged).toHaveLength(1);
    expect(merged[0]).toBe(cr[0]);
  });

  it('handles multiple nodes in one annotation', () => {
    const merged = mergeVLANAttachments([], [ln({ vlan_attachments: 'node1:a,node2:b' })]);
    expect(merged.map((m) => m.spec?.nodeName).sort()).toEqual(['node1', 'node2']);
  });

  it('ignores Layer2 networks and empty/absent annotations', () => {
    const nets = [
      ln({ name: 'l2', topology: 'Layer2' }),
      ln({ name: 'ln-empty', vlan_attachments: '' }),
      ln({ name: 'ln-none', vlan_attachments: undefined }),
    ];
    expect(mergeVLANAttachments([], nets)).toHaveLength(0);
  });
});
