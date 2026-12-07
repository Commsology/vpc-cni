import { k8sCreate, k8sUpdate, k8sDelete, k8sGet, k8sList, k8sPatch } from '@openshift-console/dynamic-plugin-sdk';
import {
  VPCSubnet,
  VirtualNetworkInterfaceResource,
  VLANAttachmentResource,
  FloatingIPResource,
  FirewallPolicy,
  WorkloadGroup,
} from './types';

// NetworkAttachmentDefinition — the per-namespace object OVN projects for a
// CUDN/UDN. A VPCVirtualMachine can only attach to a network whose NAD exists
// in the VM's namespace; we check this to prevent a doomed create.
export const NetworkAttachmentDefinitionModel = {
  // Version only — k8sList builds the URL as /apis/{apiGroup}/{apiVersion}.
  apiVersion: 'v1',
  apiGroup: 'k8s.cni.cncf.io',
  kind: 'NetworkAttachmentDefinition',
  plural: 'network-attachment-definitions',
  label: 'Network Attachment Definition',
  labelPlural: 'Network Attachment Definitions',
  abbr: 'NAD',
};

// nadExists reports whether a NetworkAttachmentDefinition named `name` exists in
// `namespace`. Uses k8sList (not k8sGet): the version-only apiVersion form is
// verified to build the correct grouped URL for k8sList in this SDK, whereas a
// per-object k8sGet builds the wrong URL for a grouped resource and 404s —
// which the caller's silent catch would misread as "network unavailable".
// Returns false on any error so the caller can warn rather than throw.
export async function nadExists(namespace: string, name: string): Promise<boolean> {
  if (!namespace || !name) return false;
  try {
    const res = await k8sList({ model: NetworkAttachmentDefinitionModel, queryParams: { ns: namespace } });
    const items = ((res as any)?.items || res || []) as Array<{ metadata?: { name?: string } }>;
    return items.some((n) => n.metadata?.name === name);
  } catch {
    return false;
  }
}

// Model definitions for Kubernetes resources
export const VPCSubnetModel = {
  apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
  apiGroup: 'vpc.rovs.ibm.com',
  kind: 'VPCSubnet',
  plural: 'vpcsubnets',
  label: 'VPC Subnet',
  labelPlural: 'VPC Subnets',
  abbr: 'VPS',
};

export const VirtualNetworkInterfaceModel = {
  apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
  apiGroup: 'vpc.rovs.ibm.com',
  kind: 'VirtualNetworkInterface',
  plural: 'virtualnetworkinterfaces',
  label: 'Virtual Network Interface',
  labelPlural: 'Virtual Network Interfaces',
  abbr: 'VNI',
};

export const VLANAttachmentModel = {
  apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
  apiGroup: 'vpc.rovs.ibm.com',
  kind: 'VLANAttachment',
  plural: 'vlanattachments',
  label: 'VLAN Attachment',
  labelPlural: 'VLAN Attachments',
  abbr: 'VLAN',
};

export const FloatingIPModel = {
  apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
  apiGroup: 'vpc.rovs.ibm.com',
  kind: 'FloatingIP',
  plural: 'floatingips',
  label: 'Floating IP',
  labelPlural: 'Floating IPs',
  abbr: 'FIP',
};

export const OS_IMAGES_NAMESPACE = 'openshift-virtualization-os-images';

export const DataSourceModel = {
  // Version only — k8sList builds the URL as /apis/{apiGroup}/{apiVersion};
  // a full "group/version" string here yields a 404 and an empty list.
  apiVersion: 'v1beta1',
  apiGroup: 'cdi.kubevirt.io',
  kind: 'DataSource',
  plural: 'datasources',
  label: 'Data Source',
  labelPlural: 'Data Sources',
  abbr: 'DS',
};

export interface DataSourceResource {
  metadata: { name: string; namespace?: string };
}

export async function listDataSources(): Promise<DataSourceResource[]> {
  const resources = await k8sList({
    model: DataSourceModel,
    queryParams: { ns: OS_IMAGES_NAMESPACE },
  });
  return ((resources as any)?.items || resources || []) as DataSourceResource[];
}

export const StorageClassModel = {
  // Version only — see DataSourceModel note above.
  apiVersion: 'v1',
  apiGroup: 'storage.k8s.io',
  kind: 'StorageClass',
  plural: 'storageclasses',
  label: 'Storage Class',
  labelPlural: 'Storage Classes',
  abbr: 'SC',
};

export interface StorageClassResource {
  metadata: { name: string };
}

export async function listStorageClasses(): Promise<StorageClassResource[]> {
  const resources = await k8sList({ model: StorageClassModel, queryParams: {} });
  return ((resources as any)?.items || resources || []) as StorageClassResource[];
}

// VPCSubnet operations
export async function createVPCSubnet(namespace: string, subnet: VPCSubnet): Promise<VPCSubnet> {
  const resource = {
    apiVersion: VPCSubnetModel.apiVersion,
    kind: VPCSubnetModel.kind,
    metadata: {
      name: subnet.name,
      namespace,
      ...(subnet.tags ? { labels: { tags: subnet.tags.join(',') } } : {}),
    },
    spec: subnet.spec,
  };
  return k8sCreate({ model: VPCSubnetModel, data: resource }) as unknown as Promise<VPCSubnet>;
}

export async function getVPCSubnet(namespace: string, name: string): Promise<VPCSubnet> {
  return k8sGet({ model: VPCSubnetModel, ns: namespace, name }) as Promise<VPCSubnet>;
}

export async function listVPCSubnets(namespace?: string): Promise<VPCSubnet[]> {
  const resources = await k8sList({
    model: VPCSubnetModel,
    queryParams: namespace ? { ns: namespace } : {},
  });
  return ((resources as any)?.items || resources || []) as VPCSubnet[];
}

export async function updateVPCSubnet(namespace: string, subnet: VPCSubnet): Promise<VPCSubnet> {
  return k8sUpdate({ model: VPCSubnetModel, data: subnet, ns: namespace }) as Promise<VPCSubnet>;
}

export async function deleteVPCSubnet(namespace: string, name: string): Promise<void> {
  await k8sDelete({
    model: VPCSubnetModel,
    resource: { metadata: { name, namespace } } as any,
  });
}

// VirtualNetworkInterface operations
export async function createVNI(namespace: string, vni: VirtualNetworkInterfaceResource): Promise<VirtualNetworkInterfaceResource> {
  const resource = {
    apiVersion: VirtualNetworkInterfaceModel.apiVersion,
    kind: VirtualNetworkInterfaceModel.kind,
    metadata: {
      name: vni.name,
      namespace,
      ...(vni.tags ? { labels: { tags: vni.tags.join(',') } } : {}),
    },
    spec: vni.spec,
  };
  return k8sCreate({ model: VirtualNetworkInterfaceModel, data: resource }) as unknown as Promise<VirtualNetworkInterfaceResource>;
}

export async function getVNI(namespace: string, name: string): Promise<VirtualNetworkInterfaceResource> {
  return k8sGet({ model: VirtualNetworkInterfaceModel, ns: namespace, name }) as Promise<VirtualNetworkInterfaceResource>;
}

export async function listVNIs(namespace?: string): Promise<VirtualNetworkInterfaceResource[]> {
  const resources = await k8sList({
    model: VirtualNetworkInterfaceModel,
    queryParams: namespace ? { ns: namespace } : {},
  });
  return ((resources as any)?.items || resources || []) as VirtualNetworkInterfaceResource[];
}

export async function updateVNI(namespace: string, vni: VirtualNetworkInterfaceResource): Promise<VirtualNetworkInterfaceResource> {
  return k8sUpdate({ model: VirtualNetworkInterfaceModel, data: vni, ns: namespace }) as Promise<VirtualNetworkInterfaceResource>;
}

export async function deleteVNI(namespace: string, name: string): Promise<void> {
  await k8sDelete({
    model: VirtualNetworkInterfaceModel,
    resource: { metadata: { name, namespace } } as any,
  });
}

// VLANAttachment operations
export async function createVLANAttachment(namespace: string, attachment: VLANAttachmentResource): Promise<VLANAttachmentResource> {
  const resource = {
    apiVersion: VLANAttachmentModel.apiVersion,
    kind: VLANAttachmentModel.kind,
    metadata: {
      name: attachment.name,
      namespace,
    },
    spec: attachment.spec,
  };
  return k8sCreate({ model: VLANAttachmentModel, data: resource }) as unknown as Promise<VLANAttachmentResource>;
}

export async function getVLANAttachment(namespace: string, name: string): Promise<VLANAttachmentResource> {
  return k8sGet({ model: VLANAttachmentModel, ns: namespace, name }) as Promise<VLANAttachmentResource>;
}

export async function listVLANAttachments(namespace?: string): Promise<VLANAttachmentResource[]> {
  const resources = await k8sList({
    model: VLANAttachmentModel,
    queryParams: namespace ? { ns: namespace } : {},
  });
  return ((resources as any)?.items || resources || []) as VLANAttachmentResource[];
}

export async function updateVLANAttachment(namespace: string, attachment: VLANAttachmentResource): Promise<VLANAttachmentResource> {
  return k8sUpdate({ model: VLANAttachmentModel, data: attachment, ns: namespace }) as Promise<VLANAttachmentResource>;
}

export async function deleteVLANAttachment(namespace: string, name: string): Promise<void> {
  await k8sDelete({
    model: VLANAttachmentModel,
    resource: { metadata: { name, namespace } } as any,
  });
}

// FloatingIP operations
export async function createFloatingIP(namespace: string, fip: FloatingIPResource): Promise<FloatingIPResource> {
  const resource = {
    apiVersion: FloatingIPModel.apiVersion,
    kind: FloatingIPModel.kind,
    metadata: {
      name: fip.name,
      namespace,
    },
    spec: fip.spec,
  };
  return k8sCreate({ model: FloatingIPModel, data: resource }) as unknown as Promise<FloatingIPResource>;
}

export async function getFloatingIP(namespace: string, name: string): Promise<FloatingIPResource> {
  return k8sGet({ model: FloatingIPModel, ns: namespace, name }) as Promise<FloatingIPResource>;
}

export async function listFloatingIPs(namespace?: string): Promise<FloatingIPResource[]> {
  const resources = await k8sList({
    model: FloatingIPModel,
    queryParams: namespace ? { ns: namespace } : {},
  });
  return ((resources as any)?.items || resources || []) as FloatingIPResource[];
}

export async function updateFloatingIP(namespace: string, fip: FloatingIPResource): Promise<FloatingIPResource> {
  return k8sUpdate({ model: FloatingIPModel, data: fip, ns: namespace }) as Promise<FloatingIPResource>;
}

export async function deleteFloatingIP(namespace: string, name: string): Promise<void> {
  await k8sDelete({
    model: FloatingIPModel,
    resource: { metadata: { name, namespace } } as any,
  });
}

// ── MultiNetworkPolicy (OVN security for secondary networks) ──
import type { MultiNetworkPolicyResource } from './multiNetworkPolicy';

export const MultiNetworkPolicyModel = {
  // Version only — see DataSourceModel note above.
  apiVersion: 'v1beta1',
  apiGroup: 'k8s.cni.cncf.io',
  kind: 'MultiNetworkPolicy',
  plural: 'multi-networkpolicies',
  label: 'MultiNetworkPolicy',
  labelPlural: 'MultiNetworkPolicies',
  abbr: 'MNP',
  // Required: the SDK only inserts /namespaces/{ns} into the URL when
  // model.namespaced && options.ns. Without this, get/create/update/delete
  // silently hit the namespace-less (cluster-scoped) URL on a real cluster.
  namespaced: true,
};

// Cluster network operator config — the `cluster` singleton whose
// spec.useMultiNetworkPolicy gates MultiNetworkPolicy enforcement.
export const NetworkOperatorConfigModel = {
  apiVersion: 'v1',
  apiGroup: 'operator.openshift.io',
  kind: 'Network',
  plural: 'networks',
  label: 'Network Operator Config',
  labelPlural: 'Network Operator Configs',
  abbr: 'NO',
};

// Throws on any error, including the CRD-absent 404 — callers distinguish
// "disabled" via isCrdMissingError.
export async function listMultiNetworkPolicies(): Promise<MultiNetworkPolicyResource[]> {
  const res = await k8sList({ model: MultiNetworkPolicyModel, queryParams: {} });
  return (((res as any)?.items || res || []) as MultiNetworkPolicyResource[]);
}

export async function getMultiNetworkPolicy(namespace: string, name: string): Promise<MultiNetworkPolicyResource> {
  return k8sGet({ model: MultiNetworkPolicyModel, name, ns: namespace }) as unknown as Promise<MultiNetworkPolicyResource>;
}

export async function createMultiNetworkPolicy(policy: MultiNetworkPolicyResource): Promise<MultiNetworkPolicyResource> {
  return k8sCreate({ model: MultiNetworkPolicyModel, data: policy }) as unknown as Promise<MultiNetworkPolicyResource>;
}

export async function updateMultiNetworkPolicy(policy: MultiNetworkPolicyResource): Promise<MultiNetworkPolicyResource> {
  return k8sUpdate({ model: MultiNetworkPolicyModel, data: policy }) as unknown as Promise<MultiNetworkPolicyResource>;
}

export async function deleteMultiNetworkPolicy(namespace: string, name: string): Promise<void> {
  await k8sDelete({ model: MultiNetworkPolicyModel, resource: { metadata: { name, namespace } } });
}

// isCrdMissingError reports whether an SDK error means "the CRD does not
// exist" (multi-network policy disabled) rather than a real failure.
export function isCrdMissingError(e: unknown): boolean {
  const err = e as { code?: number; response?: { status?: number }; message?: string };
  if (err?.code === 404 || err?.response?.status === 404) return true;
  return /could not find the requested resource|the server doesn't have a resource type/i.test(String(err?.message || ''));
}

// enableMultiNetworkPolicy flips spec.useMultiNetworkPolicy on the cluster
// network operator config. Runs as the logged-in user; RBAC applies.
export async function enableMultiNetworkPolicy(): Promise<void> {
  const cfg = (await k8sGet({ model: NetworkOperatorConfigModel, name: 'cluster' })) as {
    metadata: { name: string };
    spec?: { useMultiNetworkPolicy?: boolean } & Record<string, unknown>;
  };
  if (cfg.spec?.useMultiNetworkPolicy === true) return;
  await k8sUpdate({
    model: NetworkOperatorConfigModel,
    data: { ...cfg, spec: { ...(cfg.spec || {}), useMultiNetworkPolicy: true } },
  });
}

// ── Distributed firewall (cluster-scoped CRs) ──
export const FirewallPolicyModel = {
  // Version only — see DataSourceModel note above.
  apiVersion: 'v1alpha1',
  apiGroup: 'vpc.rovs.ibm.com',
  kind: 'FirewallPolicy',
  plural: 'firewallpolicies',
  label: 'Firewall Policy',
  labelPlural: 'Firewall Policies',
  abbr: 'FWP',
  namespaced: false,
};

export const WorkloadGroupModel = {
  apiVersion: 'v1alpha1',
  apiGroup: 'vpc.rovs.ibm.com',
  kind: 'WorkloadGroup',
  plural: 'workloadgroups',
  label: 'Workload Group',
  labelPlural: 'Workload Groups',
  abbr: 'WG',
  namespaced: false,
};

export async function getFirewallPolicy(name: string): Promise<FirewallPolicy> {
  return k8sGet({ model: FirewallPolicyModel, name }) as unknown as Promise<FirewallPolicy>;
}

export async function createFirewallPolicy(policy: FirewallPolicy): Promise<FirewallPolicy> {
  return k8sCreate({ model: FirewallPolicyModel, data: policy }) as unknown as Promise<FirewallPolicy>;
}

export async function updateFirewallPolicy(policy: FirewallPolicy): Promise<FirewallPolicy> {
  return k8sUpdate({ model: FirewallPolicyModel, data: policy }) as unknown as Promise<FirewallPolicy>;
}

// A JSON patch on /spec/suspended only, so a suspend or resume cannot
// overwrite concurrent edits to the rules. "add" sets the field whether or not
// it is already present.
export async function setFirewallPolicySuspended(name: string, suspended: boolean): Promise<FirewallPolicy> {
  return k8sPatch({
    model: FirewallPolicyModel,
    resource: { metadata: { name } },
    data: [{ op: 'add', path: '/spec/suspended', value: suspended }],
  }) as unknown as Promise<FirewallPolicy>;
}

export async function deleteFirewallPolicy(name: string): Promise<void> {
  await k8sDelete({ model: FirewallPolicyModel, resource: { metadata: { name } } });
}

export async function createWorkloadGroup(group: WorkloadGroup): Promise<WorkloadGroup> {
  return k8sCreate({ model: WorkloadGroupModel, data: group }) as unknown as Promise<WorkloadGroup>;
}

export async function updateWorkloadGroup(group: WorkloadGroup): Promise<WorkloadGroup> {
  return k8sUpdate({ model: WorkloadGroupModel, data: group }) as unknown as Promise<WorkloadGroup>;
}

export async function deleteWorkloadGroup(name: string): Promise<void> {
  await k8sDelete({ model: WorkloadGroupModel, resource: { metadata: { name } } });
}
