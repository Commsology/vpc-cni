import { WorkloadGroup } from './types';
import { isValidCidr } from '../validation/cidr';

export interface LabelPair {
  key: string;
  value: string;
}

export interface GroupFormState {
  name: string;
  labels: LabelPair[];
  namespaces: string; // comma separated
  networks: string; // comma separated
  cidrs: string; // comma separated
}

export const emptyGroupForm = (): GroupFormState => ({ name: '', labels: [], namespaces: '', networks: '', cidrs: '' });

export const splitList = (s: string): string[] =>
  s
    .split(/[,\s]+/)
    .map((x) => x.trim())
    .filter((x) => x !== '');

export function groupToFormState(g: WorkloadGroup): GroupFormState {
  return {
    name: g.metadata.name,
    labels: Object.entries(g.spec.selector?.matchLabels || {}).map(([key, value]) => ({ key, value })),
    namespaces: (g.spec.namespaces || []).join(', '),
    networks: (g.spec.networks || []).join(', '),
    cidrs: (g.spec.cidrs || []).join(', '),
  };
}

// Expressions the form cannot edit, as readable text.
export function describeExpressions(g?: WorkloadGroup): string[] {
  return ((g?.spec.selector?.matchExpressions || []) as { key?: string; operator?: string; values?: string[] }[]).map(
    (e) => [e.key, e.operator, ...(e.values || [])].filter(Boolean).join(' '),
  );
}

export function buildWorkloadGroup(form: GroupFormState, original?: WorkloadGroup): WorkloadGroup {
  const matchLabels: Record<string, string> = {};
  form.labels.forEach((l) => {
    if (l.key.trim() !== '') matchLabels[l.key.trim()] = l.value.trim();
  });
  const matchExpressions = original?.spec.selector?.matchExpressions;
  const hasLabels = Object.keys(matchLabels).length > 0;
  const hasExpr = !!matchExpressions && matchExpressions.length > 0;
  const spec: WorkloadGroup['spec'] = { ...(original?.spec || {}) };
  delete spec.selector;
  delete spec.namespaces;
  delete spec.networks;
  delete spec.cidrs;
  if (hasLabels || hasExpr) {
    spec.selector = { ...(hasLabels ? { matchLabels } : {}), ...(hasExpr ? { matchExpressions } : {}) };
  }
  const namespaces = splitList(form.namespaces);
  const networks = splitList(form.networks);
  const cidrs = splitList(form.cidrs);
  if (namespaces.length > 0) spec.namespaces = namespaces;
  if (networks.length > 0) spec.networks = networks;
  if (cidrs.length > 0) spec.cidrs = cidrs;
  return {
    apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
    kind: 'WorkloadGroup',
    ...(original || {}),
    metadata: { ...(original?.metadata || {}), name: form.name.trim() },
    spec,
  } as WorkloadGroup;
}

export interface GroupProblem {
  field: 'name' | 'labels' | 'cidrs';
  message: string;
}

export function validateGroupForm(form: GroupFormState): GroupProblem | null {
  const name = form.name.trim();
  if (name === '') return { field: 'name', message: 'Enter a name for the group.' };
  if (!/^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$/.test(name)) {
    return {
      field: 'name',
      message: 'The name must use lower-case letters, numbers, "-" and ".", and start and end with a letter or number.',
    };
  }
  const seen = new Set<string>();
  for (let i = 0; i < form.labels.length; i++) {
    const l = form.labels[i];
    const key = l.key.trim();
    if (key === '' && l.value.trim() === '') continue;
    if (key === '') return { field: 'labels', message: `Label ${i + 1}: enter a key.` };
    if (seen.has(key)) return { field: 'labels', message: `Label ${i + 1}: the key "${key}" is used twice.` };
    seen.add(key);
  }
  for (const c of splitList(form.cidrs)) {
    if (!isValidCidr(c)) {
      return { field: 'cidrs', message: `CIDR range "${c}" is not a valid IPv4 CIDR (for example 10.0.0.0/24).` };
    }
  }
  return null;
}
