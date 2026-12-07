import {
  POLICY_FOR_ANNOTATION,
  parsePolicyFor,
  parseMatchLabels,
  parsePorts,
  validatePolicyForm,
  buildMultiNetworkPolicy,
  policyToFormState,
  effectivePolicyTypes,
  restrictedPolicyTypes,
  policyEditLossiness,
  mergePolicyForPreservingForeign,
  emptyPolicyForm,
  emptyRule,
  PolicyFormState,
  MultiNetworkPolicyResource,
} from '../multiNetworkPolicy';

const baseForm = (overrides: Partial<PolicyFormState> = {}): PolicyFormState => ({
  ...emptyPolicyForm(),
  name: 'web-policy',
  namespace: 'vm-demo',
  targetNetworks: ['demo-localnet'],
  ...overrides,
});

describe('parsePolicyFor', () => {
  it('parses namespaced entries and trims whitespace', () => {
    expect(parsePolicyFor('ns1/net-a, ns2/net-b', 'own')).toEqual([
      { namespace: 'ns1', name: 'net-a' },
      { namespace: 'ns2', name: 'net-b' },
    ]);
  });
  it('resolves bare entries to the policy namespace (Multus semantics)', () => {
    expect(parsePolicyFor('net-a', 'vm-demo')).toEqual([{ namespace: 'vm-demo', name: 'net-a' }]);
  });
  it('drops malformed entries and never throws', () => {
    expect(parsePolicyFor(' , /x, a/b/c, ok/net', 'own')).toEqual([{ namespace: 'ok', name: 'net' }]);
    expect(parsePolicyFor(undefined, 'own')).toEqual([]);
  });
});

describe('parseMatchLabels', () => {
  it('parses k=v CSV', () => {
    expect(parseMatchLabels('app=web, tier=db')).toEqual({ app: 'web', tier: 'db' });
  });
  it('returns undefined for blank input', () => {
    expect(parseMatchLabels('  ')).toBeUndefined();
  });
  it('returns undefined when any entry is malformed (validation reports it)', () => {
    expect(parseMatchLabels('app=web, oops')).toBeUndefined();
  });
});

describe('parsePorts', () => {
  it('parses PROTO/port entries', () => {
    expect(parsePorts('TCP/80, UDP/53')).toEqual([
      { protocol: 'TCP', port: 80 },
      { protocol: 'UDP', port: 53 },
    ]);
  });
  it('returns [] for blank (= all ports)', () => {
    expect(parsePorts('')).toEqual([]);
  });
});

describe('validatePolicyForm', () => {
  it('accepts a minimal valid form', () => {
    expect(validatePolicyForm(baseForm())).toBeNull();
  });
  it('rejects a non-DNS-1123 name', () => {
    expect(validatePolicyForm(baseForm({ name: 'Bad_Name' }))).toMatch(/name/i);
  });
  it('rejects zero target networks', () => {
    expect(validatePolicyForm(baseForm({ targetNetworks: [] }))).toMatch(/network/i);
  });
  it('rejects an invalid CIDR in an ipBlock peer', () => {
    const form = baseForm({
      ingressEnabled: true,
      ingress: [{ ...emptyRule(), peer: { kind: 'ipBlock', cidr: '10.0.0.0/99', except: '', nsLabels: '', podLabels: '' } }],
    });
    expect(validatePolicyForm(form)).toMatch(/cidr/i);
  });
  it('rejects a truncated CIDR with missing prefix (Finding 1)', () => {
    const form = baseForm({
      ingressEnabled: true,
      ingress: [{ ...emptyRule(), peer: { kind: 'ipBlock', cidr: '10.0.0.0/', except: '', nsLabels: '', podLabels: '' } }],
    });
    expect(validatePolicyForm(form)).toMatch(/cidr/i);
  });
  it('rejects a truncated except CIDR with missing prefix (Finding 1)', () => {
    const form = baseForm({
      ingressEnabled: true,
      ingress: [{ ...emptyRule(), peer: { kind: 'ipBlock', cidr: '10.0.0.0/24', except: '10.0.0.8/', nsLabels: '', podLabels: '' } }],
    });
    expect(validatePolicyForm(form)).toMatch(/except/i);
  });
  it('rejects a malformed ports entry with extra segments (Finding 2)', () => {
    const form = baseForm({
      ingressEnabled: true,
      ingress: [{ ...emptyRule(), ports: 'TCP/80/90' }],
    });
    expect(validatePolicyForm(form)).toMatch(/port/i);
  });
  it('rejects an out-of-range port', () => {
    const form = baseForm({
      ingressEnabled: true,
      ingress: [{ ...emptyRule(), ports: 'TCP/70000' }],
    });
    expect(validatePolicyForm(form)).toMatch(/port/i);
  });
  it('rejects malformed selector labels', () => {
    expect(validatePolicyForm(baseForm({ podLabels: 'nope' }))).toMatch(/label/i);
  });
});

describe('buildMultiNetworkPolicy', () => {
  it('assembles policy-for from namespace + target networks', () => {
    const p = buildMultiNetworkPolicy(baseForm({ targetNetworks: ['net-a', 'net-b'] }));
    expect(p.metadata.annotations![POLICY_FOR_ANNOTATION]).toBe('vm-demo/net-a,vm-demo/net-b');
    expect(p.apiVersion).toBe('k8s.cni.cncf.io/v1beta1');
    expect(p.kind).toBe('MultiNetworkPolicy');
    expect(p.metadata).toMatchObject({ name: 'web-policy', namespace: 'vm-demo' });
  });
  // On a LocalNet port OVN tracks connections only for a direction with an
  // allow rule, so a policy that restricts one direction alone drops the
  // replies to the other direction's traffic (seen live, 2026-10-24). The open
  // direction is therefore written as one allow-all rule.
  it('enabled+empty is deny-all, and the other direction is written as allow-all', () => {
    const p = buildMultiNetworkPolicy(baseForm({ ingressEnabled: true, egressEnabled: false }));
    expect(p.spec.policyTypes).toEqual(['Ingress', 'Egress']);
    expect(p.spec.ingress).toEqual([]);
    expect(p.spec.egress).toEqual([{}]);
  });
  it('an egress-only policy writes ingress as allow-all', () => {
    const p = buildMultiNetworkPolicy(baseForm({ ingressEnabled: false, egressEnabled: true }));
    expect(p.spec.policyTypes).toEqual(['Ingress', 'Egress']);
    expect(p.spec.ingress).toEqual([{}]);
    expect(p.spec.egress).toEqual([]);
  });
  it('maps an ipBlock peer with excepts and ports', () => {
    const p = buildMultiNetworkPolicy(baseForm({
      ingressEnabled: true,
      ingress: [{ peer: { kind: 'ipBlock', cidr: '10.0.0.0/24', except: '10.0.0.8/32', nsLabels: '', podLabels: '' }, ports: 'TCP/443' }],
    }));
    expect(p.spec.ingress).toEqual([
      { from: [{ ipBlock: { cidr: '10.0.0.0/24', except: ['10.0.0.8/32'] } }], ports: [{ protocol: 'TCP', port: 443 }] },
    ]);
  });
  it('maps a selector peer and the pod selector', () => {
    const p = buildMultiNetworkPolicy(baseForm({
      podLabels: 'role=db',
      egressEnabled: true,
      egress: [{ peer: { kind: 'selector', cidr: '', except: '', nsLabels: 'team=a', podLabels: 'app=web' }, ports: '' }],
    }));
    expect(p.spec.podSelector).toEqual({ matchLabels: { role: 'db' } });
    expect(p.spec.egress).toEqual([
      { to: [{ namespaceSelector: { matchLabels: { team: 'a' } }, podSelector: { matchLabels: { app: 'web' } } }] },
    ]);
  });
  it('an "any" peer emits a rule without from/to (allow all)', () => {
    const p = buildMultiNetworkPolicy(baseForm({ ingressEnabled: true, ingress: [{ ...emptyRule(), ports: 'TCP/22' }] }));
    expect(p.spec.ingress).toEqual([{ ports: [{ protocol: 'TCP', port: 22 }] }]);
  });
});

describe('effectivePolicyTypes', () => {
  it('defaults to Ingress when policyTypes is unset and there are no egress rules', () => {
    expect(effectivePolicyTypes({ podSelector: {} })).toEqual(['Ingress']);
  });
  it('defaults to Ingress + Egress when policyTypes is unset but egress rules exist', () => {
    expect(effectivePolicyTypes({ podSelector: {}, egress: [{}] })).toEqual(['Ingress', 'Egress']);
  });
  it('passes an explicit policyTypes list through unchanged', () => {
    expect(effectivePolicyTypes({ podSelector: {}, policyTypes: ['Egress'] })).toEqual(['Egress']);
  });
});

describe('policyEditLossiness', () => {
  const basePolicy = (spec: Partial<MultiNetworkPolicyResource['spec']>): MultiNetworkPolicyResource => ({
    apiVersion: 'k8s.cni.cncf.io/v1beta1',
    kind: 'MultiNetworkPolicy',
    metadata: { name: 'x', namespace: 'ns1' },
    spec: { podSelector: {}, ...spec },
  });

  it('is empty for a form-authored policy (single peer, matchLabels only, numeric ports)', () => {
    const p = basePolicy({
      policyTypes: ['Ingress'],
      ingress: [{ from: [{ ipBlock: { cidr: '10.0.0.0/24' } }], ports: [{ protocol: 'TCP', port: 443 }] }],
    });
    expect(policyEditLossiness(p)).toEqual([]);
  });

  it('flags a rule with more than one peer', () => {
    const p = basePolicy({
      policyTypes: ['Ingress'],
      ingress: [{ from: [{ ipBlock: { cidr: '10.0.0.0/24' } }, { ipBlock: { cidr: '10.0.1.0/24' } }] }],
    });
    const reasons = policyEditLossiness(p);
    expect(reasons.length).toBeGreaterThan(0);
    expect(reasons.join(' ')).toMatch(/more than one peer|multiple peers/i);
  });

  it('flags matchExpressions on a peer selector', () => {
    const p = basePolicy({
      policyTypes: ['Egress'],
      egress: [{ to: [{ namespaceSelector: { matchExpressions: [{ key: 'team', operator: 'In', values: ['a'] }] } as any }] }],
    });
    const reasons = policyEditLossiness(p);
    expect(reasons.length).toBeGreaterThan(0);
    expect(reasons.join(' ')).toMatch(/matchExpressions/i);
  });

  it('flags matchExpressions on the spec-level pod selector', () => {
    const p = basePolicy({
      podSelector: { matchExpressions: [{ key: 'tier', operator: 'Exists' }] } as any,
    });
    const reasons = policyEditLossiness(p);
    expect(reasons.length).toBeGreaterThan(0);
    expect(reasons.join(' ')).toMatch(/matchExpressions/i);
  });

  it('flags a named (string) port', () => {
    const p = basePolicy({
      policyTypes: ['Ingress'],
      ingress: [{ ports: [{ protocol: 'TCP', port: 'https' as any }] }],
    });
    const reasons = policyEditLossiness(p);
    expect(reasons.length).toBeGreaterThan(0);
    expect(reasons.join(' ')).toMatch(/named port|string port/i);
  });
});

describe('mergePolicyForPreservingForeign', () => {
  it('appends foreign-namespace entries from the original annotation', () => {
    expect(
      mergePolicyForPreservingForeign('ns1/a,ns2/b', 'ns1/a,ns1/c', 'ns1'),
    ).toBe('ns1/a,ns1/c,ns2/b');
  });
  it('returns the built value unchanged when the original has no foreign entries', () => {
    expect(mergePolicyForPreservingForeign('ns1/a', 'ns1/a', 'ns1')).toBe('ns1/a');
    expect(mergePolicyForPreservingForeign(undefined, 'ns1/a', 'ns1')).toBe('ns1/a');
  });
});

describe('restrictedPolicyTypes', () => {
  it('leaves out a direction whose only rule allows everything', () => {
    const p = buildMultiNetworkPolicy(baseForm({ ingressEnabled: true }));
    expect(restrictedPolicyTypes(p.spec)).toEqual(['Ingress']);
  });
  it('keeps both directions when both restrict', () => {
    expect(restrictedPolicyTypes({ podSelector: {}, policyTypes: ['Ingress', 'Egress'], ingress: [], egress: [] }))
      .toEqual(['Ingress', 'Egress']);
  });
});

describe('policyToFormState round-trip', () => {
  it('inverts buildMultiNetworkPolicy for a representative policy', () => {
    const form = baseForm({
      podLabels: 'role=db',
      ingressEnabled: true,
      egressEnabled: true,
      ingress: [{ peer: { kind: 'ipBlock', cidr: '10.0.0.0/24', except: '10.0.0.8/32', nsLabels: '', podLabels: '' }, ports: 'TCP/443' }],
      egress: [{ peer: { kind: 'selector', cidr: '', except: '', nsLabels: 'team=a', podLabels: 'app=web' }, ports: '' }],
    });
    const rebuilt = policyToFormState(buildMultiNetworkPolicy(form));
    expect(rebuilt).toEqual(form);
  });
  it('shows the added allow-all direction as not enabled, so a one-direction form round-trips', () => {
    const form = baseForm({
      ingressEnabled: true,
      ingress: [{ peer: { kind: 'ipBlock', cidr: '10.0.0.0/24', except: '', nsLabels: '', podLabels: '' }, ports: 'TCP/443' }],
    });
    expect(policyToFormState(buildMultiNetworkPolicy(form))).toEqual(form);
  });
  it('derives ingressEnabled from effective types when policyTypes is unset (Fix 2)', () => {
    const p: MultiNetworkPolicyResource = {
      apiVersion: 'k8s.cni.cncf.io/v1beta1',
      kind: 'MultiNetworkPolicy',
      metadata: { name: 'x', namespace: 'ns1' },
      spec: {
        podSelector: {},
        ingress: [{ from: [{ ipBlock: { cidr: '10.0.0.0/24' } }] }],
      },
    };
    const form = policyToFormState(p);
    expect(form.ingressEnabled).toBe(true);
    expect(form.egressEnabled).toBe(false);
    expect(form.ingress).toHaveLength(1);
  });

  it('only own-namespace policy-for entries become target networks', () => {
    const p: MultiNetworkPolicyResource = {
      apiVersion: 'k8s.cni.cncf.io/v1beta1',
      kind: 'MultiNetworkPolicy',
      metadata: { name: 'x', namespace: 'ns1', annotations: { [POLICY_FOR_ANNOTATION]: 'ns1/a,ns2/b' } },
      spec: { podSelector: {} },
    };
    expect(policyToFormState(p).targetNetworks).toEqual(['a']);
  });
});
