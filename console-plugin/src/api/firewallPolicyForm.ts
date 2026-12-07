/**
 * Pure domain module for the firewall policy editor: form state, validation,
 * and the conversions to and from a FirewallPolicy. No React, no SDK.
 */
import { isValidCidr } from '../validation/cidr';
import { FirewallPolicy, FWCategory, FWDirection, FWPeer, FWRule, FWService } from './types';

export const FW_CATEGORIES: FWCategory[] = ['Emergency', 'Infrastructure', 'Environment', 'Application', 'Default'];
export const FW_ACTIONS = ['allow', 'deny'];
export const FW_DIRECTIONS: FWDirection[] = ['in', 'out', 'both'];
export const FW_PROTOCOLS = ['TCP', 'UDP', 'SCTP'];

export interface FwPeerForm {
  kind: 'group' | 'cidr' | 'any';
  value: string; // group name or CIDR; empty for any
}
export interface FwServiceForm {
  protocol: string;
  port: string;
  endPort: string; // empty = single port
}
export interface FwRuleForm {
  name: string;
  action: string;
  direction: FWDirection;
  peers: FwPeerForm[];
  services: FwServiceForm[];
  disabled: boolean;
  perimeter: boolean; // enforce: PerimeterToo
}
export interface FirewallFormState {
  name: string;
  category: FWCategory;
  sequence: string;
  appliedTo: string[];
  defaultAction: string;
  acknowledge: boolean;
  rules: FwRuleForm[];
}

export const emptyFwPeer = (): FwPeerForm => ({ kind: 'any', value: '' });
export const emptyFwService = (): FwServiceForm => ({ protocol: 'TCP', port: '', endPort: '' });
export const emptyFwRule = (): FwRuleForm => ({
  name: '',
  action: 'allow',
  direction: 'in',
  peers: [emptyFwPeer()],
  services: [],
  disabled: false,
  perimeter: false,
});
export const emptyFirewallForm = (): FirewallFormState => ({
  name: '',
  category: 'Application',
  sequence: '100',
  appliedTo: [],
  defaultAction: 'allow',
  acknowledge: false,
  rules: [],
});

/** Moves the rule at `index` by `delta` places; out-of-range moves change nothing. */
export function moveRule<T>(rules: T[], index: number, delta: number): T[] {
  const to = index + delta;
  if (to < 0 || to >= rules.length) return rules;
  const next = [...rules];
  [next[index], next[to]] = [next[to], next[index]];
  return next;
}

const peerToForm = (p: FWPeer): FwPeerForm =>
  p.group !== undefined && p.group !== ''
    ? { kind: 'group', value: p.group }
    : p.cidr
      ? { kind: 'cidr', value: p.cidr }
      : { kind: 'any', value: '' };

export function policyToFormState(p: FirewallPolicy): FirewallFormState {
  return {
    name: p.metadata.name,
    category: p.spec.category,
    sequence: String(p.spec.sequence),
    appliedTo: [...(p.spec.appliedTo || [])],
    defaultAction: p.spec.defaultAction || 'allow',
    acknowledge: !!p.spec.acknowledge,
    rules: (p.spec.rules || []).map((r) => ({
      name: r.name,
      action: r.action,
      direction: r.direction,
      peers: (r.peers || []).map(peerToForm),
      services: (r.services || []).map((s) => ({
        protocol: s.protocol,
        port: String(s.port),
        endPort: s.endPort !== undefined ? String(s.endPort) : '',
      })),
      disabled: !!r.disabled,
      perimeter: r.enforce === 'PerimeterToo',
    })),
  };
}

const peerFromForm = (p: FwPeerForm): FWPeer =>
  p.kind === 'group' ? { group: p.value.trim() } : p.kind === 'cidr' ? { cidr: p.value.trim() } : { any: true };

const serviceFromForm = (s: FwServiceForm): FWService => {
  const out: FWService = { protocol: s.protocol, port: Number(s.port) };
  if (s.endPort.trim() !== '') out.endPort = Number(s.endPort);
  return out;
};

const ruleFromForm = (r: FwRuleForm): FWRule => {
  const out: FWRule = {
    name: r.name.trim(),
    action: r.action,
    direction: r.direction,
    peers: r.peers.map(peerFromForm),
  };
  if (r.services.length > 0) out.services = r.services.map(serviceFromForm);
  if (r.disabled) out.disabled = true;
  out.enforce = r.perimeter ? 'PerimeterToo' : 'Auto';
  return out;
};

/**
 * Builds the object to save. With `original` (edit), everything the form does
 * not show is kept: metadata (labels, annotations, resourceVersion), status
 * and spec.suspended.
 */
export function buildFirewallPolicy(form: FirewallFormState, original?: FirewallPolicy): FirewallPolicy {
  const isDefault = form.category === 'Default';
  const spec: FirewallPolicy['spec'] = {
    ...(original?.spec || {}),
    category: form.category,
    sequence: Number(form.sequence),
    appliedTo: [...form.appliedTo],
    rules: form.rules.map(ruleFromForm),
  };
  delete spec.defaultAction;
  delete spec.acknowledge;
  if (isDefault) {
    spec.defaultAction = form.defaultAction;
    if (form.defaultAction === 'deny' && form.acknowledge) spec.acknowledge = true;
  }
  if (spec.rules && spec.rules.length === 0 && !original?.spec.rules) delete spec.rules;
  return {
    ...(original || {}),
    apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
    kind: 'FirewallPolicy',
    metadata: original ? original.metadata : { name: form.name.trim() },
    spec,
  } as FirewallPolicy;
}

/** Returns a plain-English problem with the form, or null when it can be saved. */
export function validateFirewallForm(form: FirewallFormState): string | null {
  if (!/^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$/.test(form.name) || form.name.length > 253) {
    return 'Enter a name using lowercase letters, numbers and dashes.';
  }
  if (!/^-?\d+$/.test(form.sequence.trim())) return 'Sequence must be a whole number.';
  if (form.appliedTo.length === 0) return 'Pick at least one group for "Applies to".';
  for (let i = 0; i < form.rules.length; i++) {
    const r = form.rules[i];
    const where = `Rule ${i + 1}`;
    if (r.name.trim() === '' || r.name.trim().length > 63) return `${where}: enter a name of 1 to 63 characters.`;
    if (r.peers.length === 0) return `${where}: add at least one peer.`;
    for (const p of r.peers) {
      if (p.kind === 'group' && p.value.trim() === '') return `${where}: pick a group for each group peer.`;
      if (p.kind === 'cidr' && !isValidCidr(p.value.trim())) return `${where}: "${p.value}" is not a valid IPv4 CIDR.`;
    }
    for (const s of r.services) {
      const port = Number(s.port);
      if (!/^\d+$/.test(s.port.trim()) || port < 1 || port > 65535) return `${where}: port must be 1 to 65535.`;
      if (s.endPort.trim() !== '') {
        const end = Number(s.endPort);
        if (!/^\d+$/.test(s.endPort.trim()) || end < 1 || end > 65535) return `${where}: end port must be 1 to 65535.`;
        if (end < port) return `${where}: end port must not be below the port.`;
      }
    }
  }
  if (form.category === 'Default' && form.defaultAction === 'deny' && !form.acknowledge) {
    return 'A default deny blocks every VM it covers that no rule allows. Tick the acknowledge box to save it.';
  }
  return null;
}
