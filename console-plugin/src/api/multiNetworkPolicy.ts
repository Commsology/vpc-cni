/**
 * Pure domain module for MultiNetworkPolicy (k8s.cni.cncf.io/v1beta1) —
 * the OVN-Kubernetes policy resource for secondary networks. Owns all
 * shapes and the form ↔ resource conversions. No React, no SDK.
 */
import { isValidCidr } from '../validation/cidr';

export const POLICY_FOR_ANNOTATION = 'k8s.v1.cni.cncf.io/policy-for';

// A LabelSelector as k8s defines it. The guided form only ever authors
// matchLabels; matchExpressions can only arrive from an externally-authored
// policy (kubectl/GitOps) and is opaque to the form — see policyEditLossiness.
export interface MNPLabelSelector {
  matchLabels?: Record<string, string>;
  matchExpressions?: unknown[];
}
export interface MNPPeer {
  ipBlock?: { cidr: string; except?: string[] };
  namespaceSelector?: MNPLabelSelector;
  podSelector?: MNPLabelSelector;
}
// port is normally numeric (what the form authors); a string here is a
// Kubernetes named port, which only an externally-authored policy can use.
export interface MNPPort { protocol: string; port?: number | string }
export interface MNPRule { from?: MNPPeer[]; to?: MNPPeer[]; ports?: MNPPort[] }

export interface MultiNetworkPolicyResource {
  apiVersion: 'k8s.cni.cncf.io/v1beta1';
  kind: 'MultiNetworkPolicy';
  metadata: {
    name: string;
    namespace: string;
    annotations?: Record<string, string>;
    creationTimestamp?: string;
    resourceVersion?: string;
  };
  spec: {
    podSelector: MNPLabelSelector;
    policyTypes?: ('Ingress' | 'Egress')[];
    ingress?: MNPRule[];
    egress?: MNPRule[];
  };
}

export interface PolicyPeerForm {
  kind: 'any' | 'ipBlock' | 'selector';
  cidr: string;
  except: string; // CSV of CIDRs
  nsLabels: string; // "k=v,k2=v2"
  podLabels: string; // "k=v,k2=v2"
}
export interface PolicyRuleForm { peer: PolicyPeerForm; ports: string }
export interface PolicyFormState {
  name: string;
  namespace: string;
  targetNetworks: string[];
  podLabels: string;
  ingressEnabled: boolean;
  egressEnabled: boolean;
  ingress: PolicyRuleForm[];
  egress: PolicyRuleForm[];
}

export const emptyPeer = (): PolicyPeerForm => ({ kind: 'any', cidr: '', except: '', nsLabels: '', podLabels: '' });
export const emptyRule = (): PolicyRuleForm => ({ peer: emptyPeer(), ports: '' });
export const emptyPolicyForm = (): PolicyFormState => ({
  name: '',
  namespace: '',
  targetNetworks: [],
  podLabels: '',
  ingressEnabled: false,
  egressEnabled: false,
  ingress: [],
  egress: [],
});

/** Splits a policy-for annotation. Bare entries resolve to the policy's own
 *  namespace (Multus semantics); malformed entries are dropped. */
export function parsePolicyFor(
  annotation: string | undefined,
  ownNamespace: string,
): { namespace: string; name: string }[] {
  if (!annotation) return [];
  const out: { namespace: string; name: string }[] = [];
  for (const raw of annotation.split(',')) {
    const entry = raw.trim();
    if (!entry) continue;
    const parts = entry.split('/');
    if (parts.length === 1 && parts[0]) out.push({ namespace: ownNamespace, name: parts[0] });
    else if (parts.length === 2 && parts[0] && parts[1]) out.push({ namespace: parts[0], name: parts[1] });
    // anything else: malformed, dropped
  }
  return out;
}

/** Merges a rebuilt policy-for value with an original annotation, keeping
 *  the original's entries that target OTHER namespaces (the guided form
 *  only edits own-namespace targets). Bare entries in the original count
 *  as own-namespace (Multus semantics). */
export function mergePolicyForPreservingForeign(
  original: string | undefined,
  built: string,
  ownNamespace: string,
): string {
  const foreign = parsePolicyFor(original, ownNamespace)
    .filter((t) => t.namespace !== ownNamespace)
    .map((t) => `${t.namespace}/${t.name}`);
  return [built, ...foreign].filter(Boolean).join(',');
}

/** "k=v,k2=v2" → matchLabels. Blank → undefined. Malformed → undefined
 *  (validatePolicyForm reports it; parsing stays total). */
export function parseMatchLabels(s: string): Record<string, string> | undefined {
  const trimmed = s.trim();
  if (!trimmed) return undefined;
  const labels: Record<string, string> = {};
  for (const pair of trimmed.split(',')) {
    const [k, v, ...rest] = pair.split('=');
    if (!k?.trim() || v === undefined || rest.length > 0) return undefined;
    labels[k.trim()] = v.trim();
  }
  return labels;
}

// Ports as the form authors them — always numeric (never a named port; that
// can only arrive from an externally-authored policy, see MNPPort/policyEditLossiness).
export interface FormPort { protocol: string; port?: number }

/** "TCP/80,UDP/53" → ports. Blank → [] (= all ports). Invalid entries yield
 *  NaN ports that validatePolicyForm rejects. */
export function parsePorts(s: string): FormPort[] {
  const trimmed = s.trim();
  if (!trimmed) return [];
  return trimmed.split(',').map((entry) => {
    const parts = entry.trim().split('/');
    if (parts.length > 2) return { protocol: (parts[0] || '').toUpperCase(), port: NaN };
    const [protocol, port] = parts;
    return { protocol: (protocol || '').toUpperCase(), port: port !== undefined ? Number(port) : undefined };
  });
}

const DNS1123 = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/;
const PROTOCOLS = new Set(['TCP', 'UDP', 'SCTP']);

function ruleError(rule: PolicyRuleForm, direction: string): string | null {
  const { peer } = rule;
  if (peer.kind === 'ipBlock') {
    if (!isValidCidr(peer.cidr)) return `${direction} rule: enter a valid CIDR (e.g. 10.0.0.0/24).`;
    for (const ex of peer.except.split(',').map((e) => e.trim()).filter(Boolean)) {
      if (!isValidCidr(ex)) return `${direction} rule: "except" must be valid CIDRs.`;
    }
  }
  if (peer.kind === 'selector') {
    if (!peer.nsLabels.trim() && !peer.podLabels.trim()) {
      return `${direction} rule: a selector peer needs namespace or pod labels.`;
    }
    if (peer.nsLabels.trim() && !parseMatchLabels(peer.nsLabels)) return `${direction} rule: namespace labels must be key=value pairs.`;
    if (peer.podLabels.trim() && !parseMatchLabels(peer.podLabels)) return `${direction} rule: pod labels must be key=value pairs.`;
  }
  for (const p of parsePorts(rule.ports)) {
    if (!PROTOCOLS.has(p.protocol)) return `${direction} rule: ports must be PROTOCOL/port with TCP, UDP, or SCTP.`;
    if (p.port === undefined || !Number.isInteger(p.port) || p.port < 1 || p.port > 65535) {
      return `${direction} rule: port must be an integer 1-65535.`;
    }
  }
  return null;
}

/** Returns a human-readable error, or null when the form is valid. */
export function validatePolicyForm(form: PolicyFormState): string | null {
  if (!DNS1123.test(form.name) || form.name.length > 253) {
    return 'Name must be lowercase alphanumeric with hyphens (DNS-1123).';
  }
  if (!form.namespace) return 'Choose a namespace.';
  if (form.targetNetworks.length === 0) return 'Choose at least one target network.';
  if (form.podLabels.trim() && !parseMatchLabels(form.podLabels)) {
    return 'Pod selector labels must be key=value pairs, comma-separated.';
  }
  for (const rule of form.ingressEnabled ? form.ingress : []) {
    const err = ruleError(rule, 'Ingress');
    if (err) return err;
  }
  for (const rule of form.egressEnabled ? form.egress : []) {
    const err = ruleError(rule, 'Egress');
    if (err) return err;
  }
  return null;
}

function peerFromForm(peer: PolicyPeerForm): MNPPeer | null {
  if (peer.kind === 'ipBlock') {
    const except = peer.except.split(',').map((e) => e.trim()).filter(Boolean);
    return { ipBlock: { cidr: peer.cidr.trim(), ...(except.length ? { except } : {}) } };
  }
  if (peer.kind === 'selector') {
    const ns = parseMatchLabels(peer.nsLabels);
    const pod = parseMatchLabels(peer.podLabels);
    return {
      ...(ns ? { namespaceSelector: { matchLabels: ns } } : {}),
      ...(pod ? { podSelector: { matchLabels: pod } } : {}),
    };
  }
  return null; // 'any' — no peer clause
}

function rulesFromForm(rules: PolicyRuleForm[], peerKey: 'from' | 'to'): MNPRule[] {
  return rules.map((rule) => {
    const peer = peerFromForm(rule.peer);
    const ports = parsePorts(rule.ports);
    return {
      ...(peer ? { [peerKey]: [peer] } : {}),
      ...(ports.length ? { ports } : {}),
    };
  });
}

const ALLOW_ALL: MNPRule = {};

/** A direction whose only rule allows everything restricts nothing. */
const allowsAll = (rules?: MNPRule[]): boolean =>
  rules?.length === 1 && !rules[0].from && !rules[0].to && !rules[0].ports;

/** Assembles the full resource from a VALID form (call validatePolicyForm first). */
export function buildMultiNetworkPolicy(form: PolicyFormState): MultiNetworkPolicyResource {
  // A policy that restricts one direction also writes the other as one
  // allow-all rule: on a LocalNet port OVN tracks connections only for a
  // direction with an allow rule, so leaving it out drops the replies.
  const oneSided = form.ingressEnabled !== form.egressEnabled;
  const policyTypes: ('Ingress' | 'Egress')[] = oneSided
    ? ['Ingress', 'Egress']
    : [
        ...(form.ingressEnabled ? (['Ingress'] as const) : []),
        ...(form.egressEnabled ? (['Egress'] as const) : []),
      ];
  const podLabels = parseMatchLabels(form.podLabels);
  return {
    apiVersion: 'k8s.cni.cncf.io/v1beta1',
    kind: 'MultiNetworkPolicy',
    metadata: {
      name: form.name,
      namespace: form.namespace,
      annotations: {
        [POLICY_FOR_ANNOTATION]: form.targetNetworks.map((n) => `${form.namespace}/${n}`).join(','),
      },
    },
    spec: {
      podSelector: podLabels ? { matchLabels: podLabels } : {},
      ...(policyTypes.length ? { policyTypes } : {}),
      ...(form.ingressEnabled ? { ingress: rulesFromForm(form.ingress, 'from') } : oneSided ? { ingress: [ALLOW_ALL] } : {}),
      ...(form.egressEnabled ? { egress: rulesFromForm(form.egress, 'to') } : oneSided ? { egress: [ALLOW_ALL] } : {}),
    },
  };
}

/** K8s NetworkPolicy defaulting: unset policyTypes means Ingress is
 *  enforced, plus Egress iff egress rules exist. */
export function effectivePolicyTypes(spec: MultiNetworkPolicyResource['spec']): ('Ingress' | 'Egress')[] {
  if (spec.policyTypes?.length) return spec.policyTypes;
  return ['Ingress', ...(spec.egress?.length ? (['Egress'] as const) : [])];
}

/** The directions a policy actually restricts: its effective types without a
 *  direction whose only rule allows everything. */
export function restrictedPolicyTypes(spec: MultiNetworkPolicyResource['spec']): ('Ingress' | 'Egress')[] {
  return effectivePolicyTypes(spec).filter((t) => !allowsAll(t === 'Ingress' ? spec.ingress : spec.egress));
}

const labelsToString = (labels?: Record<string, string>): string =>
  Object.entries(labels || {}).map(([k, v]) => `${k}=${v}`).join(',');

function peerToForm(peers: MNPPeer[] | undefined): PolicyPeerForm {
  const peer = peers?.[0];
  if (!peer) return emptyPeer();
  if (peer.ipBlock) {
    return { kind: 'ipBlock', cidr: peer.ipBlock.cidr, except: (peer.ipBlock.except || []).join(','), nsLabels: '', podLabels: '' };
  }
  return {
    kind: 'selector',
    cidr: '',
    except: '',
    nsLabels: labelsToString(peer.namespaceSelector?.matchLabels),
    podLabels: labelsToString(peer.podSelector?.matchLabels),
  };
}

const portsToString = (ports?: MNPPort[]): string =>
  (ports || []).map((p) => (p.port !== undefined ? `${p.protocol}/${p.port}` : p.protocol)).join(',');

/** Inverse of buildMultiNetworkPolicy, for edit prefill. Only own-namespace
 *  policy-for entries become target networks (cross-namespace entries are
 *  preserved on update via mergePolicyForPreservingForeign). */
export function policyToFormState(policy: MultiNetworkPolicyResource): PolicyFormState {
  const ns = policy.metadata.namespace;
  const targets = parsePolicyFor(policy.metadata.annotations?.[POLICY_FOR_ANNOTATION], ns)
    .filter((t) => t.namespace === ns)
    .map((t) => t.name);
  const types = effectivePolicyTypes(policy.spec);
  return {
    name: policy.metadata.name,
    namespace: ns,
    targetNetworks: targets,
    podLabels: labelsToString(policy.spec.podSelector?.matchLabels),
    ingressEnabled: types.includes('Ingress') && !allowsAll(policy.spec.ingress),
    egressEnabled: types.includes('Egress') && !allowsAll(policy.spec.egress),
    ingress: allowsAll(policy.spec.ingress) ? [] : (policy.spec.ingress || []).map((r) => ({ peer: peerToForm(r.from), ports: portsToString(r.ports) })),
    egress: allowsAll(policy.spec.egress) ? [] : (policy.spec.egress || []).map((r) => ({ peer: peerToForm(r.to), ports: portsToString(r.ports) })),
  };
}

function selectorLossReasons(selector: MNPLabelSelector | undefined, where: string): string[] {
  if (selector?.matchExpressions?.length) {
    return [`${where} uses matchExpressions, which the guided form cannot represent.`];
  }
  return [];
}

function ruleLossReasons(rule: MNPRule, direction: 'Ingress' | 'Egress'): string[] {
  const reasons: string[] = [];
  const peers = direction === 'Ingress' ? rule.from : rule.to;
  if (peers && peers.length > 1) {
    reasons.push(`${direction} rule has more than one peer; the form supports a single peer per rule.`);
  }
  for (const peer of peers || []) {
    reasons.push(...selectorLossReasons(peer.namespaceSelector, `${direction} rule namespace selector`));
    reasons.push(...selectorLossReasons(peer.podSelector, `${direction} rule pod selector`));
  }
  for (const port of rule.ports || []) {
    if (typeof port.port === 'string') {
      reasons.push(`${direction} rule uses a named port (${port.port}); the form only supports numeric ports.`);
    }
  }
  return reasons;
}

/** Human-readable reasons why the guided form cannot fully represent this
 *  policy; saving an edit would rewrite it without these features. Empty
 *  array = lossless. */
export function policyEditLossiness(policy: MultiNetworkPolicyResource): string[] {
  const reasons: string[] = [];
  reasons.push(...selectorLossReasons(policy.spec.podSelector, 'The pod selector'));
  for (const rule of policy.spec.ingress || []) reasons.push(...ruleLossReasons(rule, 'Ingress'));
  for (const rule of policy.spec.egress || []) reasons.push(...ruleLossReasons(rule, 'Egress'));
  return reasons;
}
