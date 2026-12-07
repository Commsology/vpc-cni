import { VPCLoadBalancer } from '../types';
import {
  buildLoadBalancer,
  emptyLBForm,
  exposureChanged,
  placementChanged,
  renamePool,
  keptAsIs,
  picksVMs,
  lbToFormState,
  validateLBForm,
  LBFormState,
} from '../loadBalancerForm';

const fixture = (): VPCLoadBalancer => ({
  apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
  kind: 'VPCLoadBalancer',
  metadata: { name: 'web', namespace: 'team-a', resourceVersion: '42', generation: 5 },
  spec: {
    exposure: 'public',
    placement: { network: 'vlan100' },
    securityGroupIDs: ['r010-sg1'],
    listeners: [
      { name: 'http', protocol: 'http', port: 80, pool: 'web', rules: [{ name: 'deny', match: { path: '/admin' }, action: 'reject' }] },
      { name: 'tls', protocol: 'https', port: 443, pool: 'web', tls: { secretsManagerCRN: 'crn:v1:cert' } },
    ],
    pools: [
      {
        name: 'web',
        protocol: 'http',
        algorithm: 'round_robin',
        members: {
          selector: { matchLabels: { app: 'web' } },
          network: 'vlan100',
          port: 8080,
          static: [{ address: '10.0.0.50' }],
        },
        monitor: { type: 'http', path: '/healthz', port: 8080, intervalSeconds: 5, timeoutSeconds: 2, maxRetries: 2 },
      },
    ],
  },
});

const validForm = (): LBFormState => lbToFormState(fixture());

describe('loadBalancerForm', () => {
  it('round-trips a load balancer through the form unchanged', () => {
    const x = fixture();
    expect(buildLoadBalancer(lbToFormState(x), x).spec).toEqual(x.spec);
  });

  it('keeps listener rules and static members of the original untouched', () => {
    const x = fixture();
    const form = lbToFormState(x);
    form.listeners[0].port = '8080';
    const built = buildLoadBalancer(form, x);
    expect(built.spec.listeners[0].rules).toEqual(x.spec.listeners[0].rules);
    expect(built.spec.pools[0].members.static).toEqual(x.spec.pools[0].members.static);
    expect(built.spec.listeners[0].port).toBe(8080);
  });

  it('sends back the generation it read, not the resource version', () => {
    const built = buildLoadBalancer(validForm(), fixture());
    expect(built.metadata.generation).toBe(5);
    expect(built.metadata.resourceVersion).toBeUndefined();
  });

  it('sees a change of placement on an existing load balancer', () => {
    const f = validForm();
    expect(placementChanged(f, fixture())).toBe(false);
    f.network = 'vlan200';
    expect(placementChanged(f, fixture())).toBe(true);
    const g = validForm();
    g.placementKind = 'subnet';
    g.subnetID = 'sn-1';
    expect(placementChanged(g, fixture())).toBe(true);
    expect(placementChanged(f, undefined)).toBe(false);
  });

  it('carries a pool rename to the listeners and to kept rules that forward to it', () => {
    const x = fixture();
    x.spec.listeners[0].rules = [{ name: 'api', match: { path: '/api' }, action: 'forward', pool: 'web' }];
    const f = renamePool(lbToFormState(x), 0, 'www');
    expect(f.pools[0].name).toBe('www');
    expect(f.listeners.map((l) => l.pool)).toEqual(['www', 'www']);
    const built = buildLoadBalancer(f, x);
    expect(built.spec.listeners[0].rules?.[0].pool).toBe('www');
    expect(validateLBForm(f)).toBeNull();
  });

  it.each(['interval', 'timeout', 'retries'] as const)('refuses a health check %s that is not a whole number', (k) => {
    const f = validForm();
    f.pools[0].monitor[k] = '5s';
    expect(validateLBForm(f)).toEqual(expect.objectContaining({ field: `pools.0.monitor.${k}` }));
  });

  it('sends no path for a tcp health check', () => {
    const f = validForm();
    f.pools[0].monitor.type = 'tcp';
    expect(buildLoadBalancer(f, fixture()).spec.pools[0].monitor.path).toBeUndefined();
  });

  it('describes what it keeps as it is', () => {
    expect(keptAsIs(fixture())).toEqual(['listener http: 1 rule', 'pool web: static member 10.0.0.50']);
    expect(keptAsIs(undefined)).toEqual([]);
  });

  it('lists label rules other than "equals" as kept', () => {
    const lb = fixture();
    lb.spec.pools[0].members.selector = { matchExpressions: [{ key: 'tier', operator: 'In', values: ['web'] }] };
    expect(keptAsIs(lb)).toContain('pool web: 1 advanced label rule');
  });

  it('knows a pool picks VMs by labels or by kept advanced label rules', () => {
    const lb = fixture();
    const pool = lbToFormState(lb).pools[0];
    expect(picksVMs(pool)).toBe(true);
    const bare = { ...pool, labels: [] };
    expect(picksVMs(bare)).toBe(false);
    lb.spec.pools[0].members.selector = { matchExpressions: [{ key: 'tier', operator: 'Exists' }] };
    expect(picksVMs(bare, lb.spec.pools[0])).toBe(true);
  });

  it('requires a choice of who connects', () => {
    const f = { ...emptyLBForm(), name: 'web', namespace: 'team-a' };
    expect(validateLBForm(f)?.field).toBe('exposure');
  });

  it.each(['0', '70000', 'x'])('refuses listener port %s', (port) => {
    const f = validForm();
    f.listeners[0].port = port;
    expect(validateLBForm(f)).toEqual(expect.objectContaining({ field: 'listeners.0.port' }));
  });

  it('refuses a listener whose pool does not exist', () => {
    const f = validForm();
    f.listeners[0].pool = 'missing';
    expect(validateLBForm(f)).toEqual(expect.objectContaining({ field: 'listeners.0.pool' }));
  });

  it('refuses https without a certificate', () => {
    const f = validForm();
    f.listeners[1].certificateCRN = '';
    expect(validateLBForm(f)).toEqual(expect.objectContaining({ field: 'listeners.1.certificateCRN' }));
  });

  it('allows a pool without labels and sends an empty selector', () => {
    const f = validForm();
    f.pools[0].labels = [];
    expect(validateLBForm(f)).toBeNull();
    expect(buildLoadBalancer(f, fixture()).spec.pools[0].members.selector).toEqual({});
  });

  it('needs a name, a namespace and a place', () => {
    const f = validForm();
    f.name = '';
    expect(validateLBForm(f)?.field).toBe('name');
    const g = validForm();
    g.network = '';
    expect(validateLBForm(g)?.field).toBe('network');
  });

  it('sees a change of exposure only on an existing load balancer', () => {
    const f = validForm();
    expect(exposureChanged(f, fixture())).toBe(false);
    f.exposure = 'vpc';
    expect(exposureChanged(f, fixture())).toBe(true);
    expect(exposureChanged(f, undefined)).toBe(false);
  });
});

const gatewayFixture = (): VPCLoadBalancer => ({
  apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
  kind: 'VPCLoadBalancer',
  metadata: { name: 'dns', namespace: 'team-a', generation: 2 },
  spec: {
    exposure: 'segment',
    placement: { gateway: 'gw1', network: 'l2a', vip: '10.1.0.10' },
    sourceNAT: 'transparent',
    listeners: [
      { name: 'dns', protocol: 'udp', port: 53, pool: 'dns' },
      { name: 'web', protocol: 'https', port: 443, pool: 'web', tls: { secretRef: 'web-tls' } },
    ],
    pools: [
      { name: 'dns', protocol: 'udp', algorithm: 'round_robin', members: { selector: { matchLabels: { app: 'dns' } }, network: 'l2a', port: 53 }, monitor: { type: 'udp' } },
      { name: 'web', protocol: 'http', algorithm: 'round_robin', members: { selector: { matchLabels: { app: 'web' } }, network: 'l2a', port: 8080 }, monitor: { type: 'http', path: '/' } },
    ],
  },
});

describe('loadBalancerForm, gateway engine', () => {
  it('round-trips a gateway load balancer through the form unchanged', () => {
    const x = gatewayFixture();
    const form = lbToFormState(x);
    expect(form.exposure).toBe('segment');
    expect(form.placementKind).toBe('gateway');
    expect(form.gateway).toBe('gw1');
    expect(form.vip).toBe('10.1.0.10');
    expect(form.sourceNAT).toBe('transparent');
    expect(form.listeners[1].secretRef).toBe('web-tls');
    expect(buildLoadBalancer(form, x).spec).toEqual(x.spec);
  });

  it('sends only the gateway for a public load balancer in a gateway', () => {
    const f = lbToFormState(gatewayFixture());
    f.exposure = 'public';
    f.vip = '10.1.0.10';
    const built = buildLoadBalancer(f, undefined);
    expect(built.spec.placement).toEqual({ gateway: 'gw1' });
  });

  it('drops the gateway fields when the load balancer leaves the gateway', () => {
    const f = lbToFormState(gatewayFixture());
    f.exposure = 'vpc';
    f.placementKind = 'network';
    f.network = 'vlan100';
    f.listeners = [f.listeners[1]];
    f.listeners[0].certificateCRN = 'crn:v1:cert';
    f.pools = [f.pools[1]];
    const built = buildLoadBalancer(f, gatewayFixture());
    expect(built.spec.placement).toEqual({ network: 'vlan100' });
    expect(built.spec.sourceNAT).toBeUndefined();
    expect(built.spec.listeners[0].tls).toEqual({ secretsManagerCRN: 'crn:v1:cert' });
  });

  it('needs a gateway for VMs on a network and for UDP', () => {
    const f = lbToFormState(gatewayFixture());
    f.placementKind = 'network';
    expect(validateLBForm(f)?.message).toBe('VMs on a network are served by a gateway: choose "In a gateway".');
    f.exposure = 'vpc';
    expect(validateLBForm(f)?.message).toBe('Listener 1: UDP is served by a gateway: choose "In a gateway".');
  });

  it('asks for the gateway, its network, and a TLS Secret', () => {
    const f = lbToFormState(gatewayFixture());
    f.gateway = '';
    expect(validateLBForm(f)?.field).toBe('gateway');
    f.gateway = 'gw1';
    f.network = '';
    expect(validateLBForm(f)?.field).toBe('network');
    f.network = 'l2a';
    f.listeners[1].secretRef = '';
    expect(validateLBForm(f)?.message).toBe('Listener 2: https in a gateway needs a TLS Secret in this namespace.');
  });

  it('counts a move to another gateway or address as a placement change', () => {
    const x = gatewayFixture();
    const f = lbToFormState(x);
    expect(placementChanged(f, x)).toBe(false);
    f.vip = '10.1.0.11';
    expect(placementChanged(f, x)).toBe(true);
  });
});

describe('loadBalancerForm, engine', () => {
  it('drops an explicit vpc-alb engine when the load balancer moves into a gateway', () => {
    const x = fixture();
    x.spec.engine = 'vpc-alb';
    const f = lbToFormState(x);
    f.placementKind = 'gateway';
    f.gateway = 'gw1';
    f.network = 'l2a';
    f.listeners = [f.listeners[0]];
    expect(buildLoadBalancer(f, x).spec.engine).toBeUndefined();
  });
});
