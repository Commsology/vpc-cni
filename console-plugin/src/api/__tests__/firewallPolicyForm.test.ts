import { FirewallPolicy } from '../types';
import {
  buildFirewallPolicy,
  policyToFormState,
  validateFirewallForm,
  emptyFirewallForm,
  emptyFwRule,
  moveRule,
} from '../firewallPolicyForm';

const full = (): FirewallPolicy => ({
  apiVersion: 'vpc.rovs.ibm.com/v1alpha1',
  kind: 'FirewallPolicy',
  metadata: {
    name: 'base',
    resourceVersion: '77',
    labels: { team: 'net' },
    annotations: { note: 'keep' },
  } as FirewallPolicy['metadata'],
  spec: {
    category: 'Default',
    sequence: 40,
    appliedTo: ['web', 'db'],
    defaultAction: 'deny',
    acknowledge: true,
    suspended: true,
    rules: [
      {
        name: 'allow-web',
        action: 'allow',
        direction: 'in',
        peers: [{ group: 'web' }, { cidr: '10.0.0.0/8' }, { any: true }],
        services: [
          { protocol: 'TCP', port: 443 },
          { protocol: 'UDP', port: 5000, endPort: 5100 },
        ],
        disabled: true,
        enforce: 'PerimeterToo',
      },
      { name: 'block', action: 'deny', direction: 'both', peers: [{ any: true }], enforce: 'Auto' },
    ],
  },
  status: { observedGeneration: 3 },
});

describe('firewallPolicyForm', () => {
  it('round-trips a policy with every field', () => {
    const p = full();
    expect(buildFirewallPolicy(policyToFormState(p), p)).toEqual(p);
  });

  it('keeps fields the form does not show on edit', () => {
    const p = full();
    const form = policyToFormState(p);
    form.sequence = '50';
    const out = buildFirewallPolicy(form, p);
    expect((out.metadata as any).labels).toEqual({ team: 'net' });
    expect(out.metadata.resourceVersion).toBe('77');
    expect(out.status).toEqual({ observedGeneration: 3 });
    expect(out.spec.suspended).toBe(true);
    expect(out.spec.sequence).toBe(50);
  });

  it('drops defaultAction and acknowledge when the category is not Default', () => {
    const p = full();
    const form = policyToFormState(p);
    form.category = 'Application';
    const out = buildFirewallPolicy(form, p);
    expect(out.spec.defaultAction).toBeUndefined();
    expect(out.spec.acknowledge).toBeUndefined();
  });

  it('builds a new policy with no resourceVersion', () => {
    const form = emptyFirewallForm();
    form.name = 'fresh';
    form.appliedTo = ['web'];
    const out = buildFirewallPolicy(form);
    expect(out.metadata).toEqual({ name: 'fresh' });
    expect(out.spec.category).toBe('Application');
  });

  it('only sends acknowledge for a Default deny', () => {
    const form = emptyFirewallForm();
    form.name = 'd';
    form.category = 'Default';
    form.appliedTo = ['web'];
    form.defaultAction = 'allow';
    form.acknowledge = true;
    expect(buildFirewallPolicy(form).spec.acknowledge).toBeUndefined();
    form.defaultAction = 'deny';
    expect(buildFirewallPolicy(form).spec.acknowledge).toBe(true);
  });

  it('moveRule swaps neighbours and ignores the ends', () => {
    const a = { ...emptyFwRule(), name: 'a' };
    const b = { ...emptyFwRule(), name: 'b' };
    const c = { ...emptyFwRule(), name: 'c' };
    expect(moveRule([a, b, c], 2, -1).map((r) => r.name)).toEqual(['a', 'c', 'b']);
    expect(moveRule([a, b, c], 0, 1).map((r) => r.name)).toEqual(['b', 'a', 'c']);
    expect(moveRule([a, b, c], 0, -1).map((r) => r.name)).toEqual(['a', 'b', 'c']);
    expect(moveRule([a, b, c], 2, 1).map((r) => r.name)).toEqual(['a', 'b', 'c']);
  });

  describe('validateFirewallForm', () => {
    const ok = () => {
      const f = emptyFirewallForm();
      f.name = 'web';
      f.appliedTo = ['web'];
      return f;
    };
    it('accepts a minimal form', () => expect(validateFirewallForm(ok())).toBeNull());
    it('needs a valid name', () => {
      const f = ok();
      f.name = 'Bad Name';
      expect(validateFirewallForm(f)).toMatch(/name/i);
    });
    it('needs at least one applied-to group', () => {
      const f = ok();
      f.appliedTo = [];
      expect(validateFirewallForm(f)).toMatch(/group/i);
    });
    it('needs a whole-number sequence', () => {
      const f = ok();
      f.sequence = '1.5';
      expect(validateFirewallForm(f)).toMatch(/sequence/i);
    });
    it('checks rule name, peer and port', () => {
      const f = ok();
      f.rules = [emptyFwRule()];
      expect(validateFirewallForm(f)).toMatch(/rule 1.*name/i);
      f.rules[0].name = 'r';
      f.rules[0].peers = [{ kind: 'cidr', value: 'nope' }];
      expect(validateFirewallForm(f)).toMatch(/CIDR/);
      f.rules[0].peers = [{ kind: 'any', value: '' }];
      f.rules[0].services = [{ protocol: 'TCP', port: '70000', endPort: '' }];
      expect(validateFirewallForm(f)).toMatch(/port/i);
      f.rules[0].services = [{ protocol: 'TCP', port: '100', endPort: '50' }];
      expect(validateFirewallForm(f)).toMatch(/end port/i);
    });
    it('blocks a Default deny until acknowledged', () => {
      const f = ok();
      f.category = 'Default';
      f.defaultAction = 'deny';
      expect(validateFirewallForm(f)).toMatch(/acknowledge/i);
      f.acknowledge = true;
      expect(validateFirewallForm(f)).toBeNull();
    });
  });
});
