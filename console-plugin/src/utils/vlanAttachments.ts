import { VLANAttachmentResource, NetworkDefinition } from '../api/types';

// mergeVLANAttachments returns the CR-backed VLAN attachments plus synthetic
// rows derived from LocalNet CUDN `vlan_attachments` annotations. This surfaces
// attachments the operator recorded in VPC (and on the CUDN) but whose
// VLANAttachment CR is missing — e.g. removed by another controller. Dedup is by
// node + VLAN so a real CR always wins over a synthesized row.
export function mergeVLANAttachments(
  crAttachments: VLANAttachmentResource[],
  networks: NetworkDefinition[],
): VLANAttachmentResource[] {
  const seen = new Set<string>();
  for (const a of crAttachments) {
    seen.add(`${a.spec?.nodeName ?? ''}:${a.spec?.vlanID ?? ''}`);
  }

  const synthetic: VLANAttachmentResource[] = [];
  for (const net of networks) {
    if (net.topology !== 'LocalNet' || !net.vlan_attachments) continue;
    const vlanID = net.vlan_id ? parseInt(net.vlan_id, 10) : 0;
    for (const entry of net.vlan_attachments.split(',')) {
      const trimmed = entry.trim();
      if (!trimmed) continue;
      const idx = trimmed.indexOf(':');
      const node = idx > 0 ? trimmed.slice(0, idx) : trimmed;
      const key = `${node}:${vlanID}`;
      if (seen.has(key)) continue;
      seen.add(key);
      const name = `${net.name}-${node}-vlan${net.vlan_id ?? ''}`;
      synthetic.push({
        id: name,
        name,
        metadata: {
          name,
          labels: { 'vpc.rovs.ibm.com/network': net.name },
        },
        spec: { bmServerID: '', vlanID, subnetRef: net.name, nodeName: node },
        status: { attachmentStatus: 'attached', syncStatus: 'Synced' },
      });
    }
  }
  return [...crAttachments, ...synthetic];
}
