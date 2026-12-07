import { LBListener, LBPool, LBProtocol, VPCLoadBalancer } from './types';
import { LabelPair, splitList } from './workloadGroupForm';

// The form edits listeners, pools, the label picker, the health check and
// security groups (spec decision 34). Everything else of an existing load
// balancer, such as listener rules and static members, is kept as it is.

export interface LBListenerForm {
  from?: string; // the listener's name in the original, if it came from one
  name: string;
  protocol: LBProtocol;
  port: string;
  pool: string;
  certificateCRN: string; // https on a VPC load balancer
  secretRef: string; // https in a gateway
}

export interface LBMonitorForm {
  type: string;
  path: string;
  port: string;
  interval: string;
  timeout: string;
  retries: string;
}

export interface LBPoolForm {
  from?: string; // the pool's name in the original, if it came from one
  name: string;
  protocol: LBProtocol;
  algorithm: string;
  labels: LabelPair[];
  network: string;
  port: string;
  monitor: LBMonitorForm;
}

export interface LBFormState {
  name: string;
  namespace: string;
  exposure: 'public' | 'vpc' | 'segment' | '';
  placementKind: 'network' | 'subnet' | 'gateway';
  network: string; // the network whose subnet holds it, or the gateway network it listens on
  subnetID: string;
  gateway: string;
  vip: string;
  sourceNAT: 'automap' | 'transparent';
  securityGroupIDs: string; // comma separated
  listeners: LBListenerForm[];
  pools: LBPoolForm[];
}

export interface LBFormProblem {
  field: string;
  message: string;
}

export const emptyLBPool = (): LBPoolForm => ({
  name: '',
  protocol: 'http',
  algorithm: 'round_robin',
  labels: [],
  network: '',
  port: '',
  monitor: { type: 'http', path: '/', port: '', interval: '', timeout: '', retries: '' },
});

export const emptyLBListener = (): LBListenerForm => ({ name: '', protocol: 'http', port: '', pool: '', certificateCRN: '', secretRef: '' });

export const emptyLBForm = (): LBFormState => ({
  name: '',
  namespace: '',
  exposure: '',
  placementKind: 'network',
  network: '',
  subnetID: '',
  gateway: '',
  vip: '',
  sourceNAT: 'automap',
  securityGroupIDs: '',
  listeners: [emptyLBListener()],
  pools: [emptyLBPool()],
});

const numText = (n?: number): string => (n === undefined || n === null ? '' : String(n));

export function lbToFormState(lb: VPCLoadBalancer): LBFormState {
  const s = lb.spec;
  return {
    name: lb.metadata.name,
    namespace: lb.metadata.namespace,
    exposure: s.exposure === 'public' || s.exposure === 'vpc' || s.exposure === 'segment' ? s.exposure : '',
    placementKind: s.placement.gateway ? 'gateway' : s.placement.subnetID ? 'subnet' : 'network',
    network: s.placement.network || '',
    subnetID: s.placement.subnetID || '',
    gateway: s.placement.gateway || '',
    vip: s.placement.vip || '',
    sourceNAT: s.sourceNAT === 'transparent' ? 'transparent' : 'automap',
    securityGroupIDs: (s.securityGroupIDs || []).join(', '),
    listeners: s.listeners.map((l) => ({
      from: l.name,
      name: l.name,
      protocol: l.protocol,
      port: numText(l.port),
      pool: l.pool,
      certificateCRN: l.tls?.secretsManagerCRN || '',
      secretRef: l.tls?.secretRef || '',
    })),
    pools: s.pools.map((p) => ({
      from: p.name,
      name: p.name,
      protocol: p.protocol,
      algorithm: p.algorithm || 'round_robin',
      labels: Object.entries(p.members.selector?.matchLabels || {}).map(([key, value]) => ({ key, value })),
      network: p.members.network,
      port: numText(p.members.port),
      monitor: {
        type: p.monitor.type,
        path: p.monitor.path || '',
        port: numText(p.monitor.port),
        interval: numText(p.monitor.intervalSeconds),
        timeout: numText(p.monitor.timeoutSeconds),
        retries: numText(p.monitor.maxRetries),
      },
    })),
  };
}

// asPort is the number of a port field, or NaN when it is not a valid port.
const asPort = (s: string): number => (/^\d+$/.test(s.trim()) && +s >= 1 && +s <= 65535 ? +s : NaN);

// setOrDrop sets obj[key] to the number in text, or removes it when text is empty.
function setOrDrop<T extends object>(obj: T, key: keyof T, text: string): void {
  if (text.trim() === '') delete obj[key];
  else (obj as Record<keyof T, unknown>)[key] = Number(text);
}

function buildListener(f: LBListenerForm, renames: Map<string, string>, inGateway: boolean, original?: LBListener): LBListener {
  const l: LBListener = { ...(original || ({} as LBListener)), name: f.name.trim(), protocol: f.protocol, port: Number(f.port), pool: f.pool };
  if (l.rules) l.rules = l.rules.map((r) => (r.pool && renames.has(r.pool) ? { ...r, pool: renames.get(r.pool) } : r));
  // A gateway reads its certificate from a Secret; a VPC load balancer from Secrets Manager.
  if (f.protocol !== 'https') delete l.tls;
  else if (inGateway) l.tls = { secretRef: f.secretRef.trim() };
  else l.tls = { secretsManagerCRN: f.certificateCRN.trim() };
  return l;
}

export function buildPool(f: LBPoolForm, original?: LBPool): LBPool {
  const matchLabels: Record<string, string> = {};
  f.labels.forEach((l) => {
    if (l.key.trim() !== '') matchLabels[l.key.trim()] = l.value.trim();
  });
  const selector = { ...(original?.members.selector || {}) };
  delete selector.matchLabels;
  if (Object.keys(matchLabels).length > 0) selector.matchLabels = matchLabels;
  const monitor = { ...(original?.monitor || {}), type: f.monitor.type };
  if (f.monitor.type === 'tcp' || f.monitor.path.trim() === '') delete monitor.path;
  else monitor.path = f.monitor.path.trim();
  setOrDrop(monitor, 'port', f.monitor.port);
  setOrDrop(monitor, 'intervalSeconds', f.monitor.interval);
  setOrDrop(monitor, 'timeoutSeconds', f.monitor.timeout);
  setOrDrop(monitor, 'maxRetries', f.monitor.retries);
  return {
    ...(original || ({} as LBPool)),
    name: f.name.trim(),
    protocol: f.protocol,
    algorithm: f.algorithm,
    members: { ...(original?.members || ({} as LBPool['members'])), selector, network: f.network.trim(), port: Number(f.port) },
    monitor,
  };
}

export function buildLoadBalancer(form: LBFormState, original?: VPCLoadBalancer): VPCLoadBalancer {
  const o = original?.spec;
  const placement = { ...(o?.placement || {}) };
  delete placement.network;
  delete placement.subnetID;
  delete placement.gateway;
  delete placement.vip;
  const inGateway = form.placementKind === 'gateway';
  if (inGateway) {
    // A public load balancer in a gateway listens on its floating IP.
    placement.gateway = form.gateway.trim();
    if (form.exposure !== 'public') {
      placement.network = form.network.trim();
      if (form.vip.trim() !== '') placement.vip = form.vip.trim();
    }
  } else if (form.placementKind === 'subnet') placement.subnetID = form.subnetID.trim();
  else placement.network = form.network.trim();
  // A pool renamed in the form: kept rules that forward to it follow the rename.
  const renames = new Map<string, string>();
  form.pools.forEach((p) => {
    if (p.from && p.from !== p.name.trim()) renames.set(p.from, p.name.trim());
  });
  const spec: VPCLoadBalancer['spec'] = {
    ...(o || ({} as VPCLoadBalancer['spec'])),
    exposure: form.exposure as VPCLoadBalancer['spec']['exposure'],
    placement,
    listeners: form.listeners.map((l) => buildListener(l, renames, inGateway, o?.listeners.find((x) => x.name === l.from))),
    pools: form.pools.map((p) => buildPool(p, o?.pools.find((x) => x.name === p.from))),
  };
  // An explicit vpc-alb engine would refuse the gateway: placing it in a gateway picks the gateway engine.
  if (inGateway && spec.engine === 'vpc-alb') delete spec.engine;
  if (inGateway && form.sourceNAT === 'transparent') spec.sourceNAT = 'transparent';
  else delete spec.sourceNAT;
  const sgs = splitList(form.securityGroupIDs);
  if (sgs.length > 0) spec.securityGroupIDs = sgs;
  else delete spec.securityGroupIDs;
  return {
    apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
    kind: 'VPCLoadBalancer',
    metadata: {
      name: form.name.trim(),
      namespace: form.namespace.trim(),
      // The BFF refuses the edit if the spec changed since this generation was read.
      ...(original?.metadata.generation ? { generation: original.metadata.generation } : {}),
    },
    spec,
  };
}

const NAME = /^[a-z0-9]([-a-z0-9]*[a-z0-9])?$/;

export function validateLBForm(form: LBFormState): LBFormProblem | null {
  if (!NAME.test(form.name.trim())) return { field: 'name', message: 'Enter a name of lower-case letters, digits and dashes.' };
  if (!NAME.test(form.namespace.trim())) return { field: 'namespace', message: 'Enter the namespace of the VMs.' };
  if (form.exposure === '') return { field: 'exposure', message: 'Choose who connects.' };
  const inGateway = form.placementKind === 'gateway';
  if (form.exposure === 'segment' && !inGateway)
    return { field: 'placement', message: 'VMs on a network are served by a gateway: choose "In a gateway".' };
  const udpAt = form.listeners.findIndex((l) => l.protocol === 'udp');
  if (udpAt >= 0 && !inGateway)
    return { field: `listeners.${udpAt}.protocol`, message: `Listener ${udpAt + 1}: UDP is served by a gateway: choose "In a gateway".` };
  if (inGateway && form.gateway.trim() === '') return { field: 'gateway', message: 'Choose the gateway.' };
  if (inGateway && form.exposure !== 'public' && form.network.trim() === '')
    return { field: 'network', message: 'Choose the gateway network the load balancer listens on.' };
  if (inGateway && form.vip.trim() !== '' && !/^\d{1,3}(\.\d{1,3}){3}$/.test(form.vip.trim()))
    return { field: 'vip', message: 'The address must be an IPv4 address, or empty for the gateway\'s own address.' };
  if (form.placementKind === 'network' && form.network.trim() === '')
    return { field: 'network', message: 'Choose the network whose subnet holds the load balancer.' };
  if (form.placementKind === 'subnet' && form.subnetID.trim() === '')
    return { field: 'subnetID', message: 'Enter the VPC subnet ID that holds the load balancer.' };
  if (form.pools.length === 0) return { field: 'pools', message: 'Add a pool.' };
  const pools = new Set<string>();
  for (let i = 0; i < form.pools.length; i++) {
    const p = form.pools[i];
    if (!NAME.test(p.name.trim())) return { field: `pools.${i}.name`, message: `Pool ${i + 1}: enter a name.` };
    if (pools.has(p.name.trim())) return { field: `pools.${i}.name`, message: `Pool ${i + 1}: the name ${p.name} is used twice.` };
    pools.add(p.name.trim());
    if (p.network.trim() === '') return { field: `pools.${i}.network`, message: `Pool ${i + 1}: choose the network of the VMs.` };
    if (isNaN(asPort(p.port))) return { field: `pools.${i}.port`, message: `Pool ${i + 1}: enter the VMs' port, 1 to 65535.` };
    if (p.monitor.port.trim() !== '' && isNaN(asPort(p.monitor.port)))
      return { field: `pools.${i}.monitor.port`, message: `Pool ${i + 1}: the health check port must be 1 to 65535.` };
    for (const [k, words] of [
      ['interval', 'interval'],
      ['timeout', 'timeout'],
      ['retries', 'retries'],
    ] as const) {
      if (p.monitor[k].trim() !== '' && !/^\d+$/.test(p.monitor[k].trim()))
        return { field: `pools.${i}.monitor.${k}`, message: `Pool ${i + 1}: the health check ${words} must be a whole number.` };
    }
  }
  if (form.listeners.length === 0) return { field: 'listeners', message: 'Add a listener.' };
  for (let i = 0; i < form.listeners.length; i++) {
    const l = form.listeners[i];
    if (!NAME.test(l.name.trim())) return { field: `listeners.${i}.name`, message: `Listener ${i + 1}: enter a name.` };
    if (isNaN(asPort(l.port))) return { field: `listeners.${i}.port`, message: `Listener ${i + 1}: enter a port, 1 to 65535.` };
    if (!pools.has(l.pool)) return { field: `listeners.${i}.pool`, message: `Listener ${i + 1}: choose one of the pools.` };
    if (l.protocol === 'https' && inGateway && l.secretRef.trim() === '')
      return { field: `listeners.${i}.secretRef`, message: `Listener ${i + 1}: https in a gateway needs a TLS Secret in this namespace.` };
    if (l.protocol === 'https' && !inGateway && l.certificateCRN.trim() === '')
      return { field: `listeners.${i}.certificateCRN`, message: `Listener ${i + 1}: https needs a certificate CRN from Secrets Manager.` };
  }
  return null;
}

// exposureChanged is true when an existing load balancer would change who
// connects. The VPC load balancer is then rebuilt and its address changes.
export const exposureChanged = (form: LBFormState, original?: VPCLoadBalancer): boolean =>
  !!original && form.exposure !== original.spec.exposure;

// placementChanged is true when an existing load balancer would move to
// another network or subnet. The VPC load balancer is then rebuilt and its
// address changes.
export function placementChanged(form: LBFormState, original?: VPCLoadBalancer): boolean {
  if (!original) return false;
  const p = original.spec.placement;
  if (form.placementKind === 'gateway')
    return form.gateway.trim() !== (p.gateway || '') || form.network.trim() !== (p.network || '') || form.vip.trim() !== (p.vip || '');
  if (p.gateway) return true;
  if (form.placementKind === 'subnet') return form.subnetID.trim() !== (p.subnetID || '');
  return form.network.trim() !== (p.network || '');
}

// renamePool renames pool i and moves the listeners that used its old name.
export function renamePool(form: LBFormState, i: number, name: string): LBFormState {
  const old = form.pools[i].name.trim();
  return {
    ...form,
    pools: form.pools.map((p, idx) => (idx === i ? { ...p, name } : p)),
    listeners: form.listeners.map((l) => (old !== '' && l.pool === old ? { ...l, pool: name.trim() } : l)),
  };
}

// keptAsIs describes what the form does not edit and keeps unchanged.
export function keptAsIs(original?: VPCLoadBalancer): string[] {
  if (!original) return [];
  const out: string[] = [];
  original.spec.listeners.forEach((l) => {
    const n = l.rules?.length || 0;
    if (n > 0) out.push(`listener ${l.name}: ${n} ${n === 1 ? 'rule' : 'rules'}`);
  });
  original.spec.pools.forEach((p) => {
    const n = p.members.selector?.matchExpressions?.length || 0;
    if (n > 0) out.push(`pool ${p.name}: ${n} advanced label ${n === 1 ? 'rule' : 'rules'}`);
    (p.members.static || []).forEach((s) => out.push(`pool ${p.name}: static member ${s.address}`));
  });
  return out;
}

// picksVMs says whether a pool picks VMs at all: by a label in the form, or by
// an advanced label rule the original keeps. With neither it takes none.
export const picksVMs = (p: LBPoolForm, original?: LBPool): boolean =>
  p.labels.some((l) => l.key.trim() !== '') || (original?.members.selector?.matchExpressions?.length || 0) > 0;
