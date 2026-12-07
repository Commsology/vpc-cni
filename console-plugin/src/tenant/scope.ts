import { useEffect, useState } from 'react';
import { useAccessReview } from '@openshift-console/dynamic-plugin-sdk';
import apiClient from '../api/client';
import { Tenant, TenantCounts } from '../api/types';

// --- the tenant list, kept for a short time so every page does not ask again ---

const TTL_MS = 30_000;
let cache: { at: number; tenants: Tenant[] } | null = null;
let inflight: Promise<Tenant[]> | null = null;

export function resetTenantCache(): void {
  cache = null;
  inflight = null;
}

export async function loadTenants(): Promise<Tenant[]> {
  if (cache && Date.now() - cache.at < TTL_MS) {
    return cache.tenants;
  }
  if (!inflight) {
    inflight = (async () => {
      try {
        if (typeof apiClient?.listTenants !== 'function') {
          return [];
        }
        const resp = await apiClient.listTenants();
        const tenants = resp?.data ?? [];
        cache = { at: Date.now(), tenants };
        return tenants;
      } catch {
        return [];
      } finally {
        inflight = null;
      }
    })();
  }
  return inflight;
}

// --- the tenant chosen in the page header, kept in the browser ---

const KEY = 'vpc-networking.tenant';
export const ALL_TENANTS = 'all';
let selected = ALL_TENANTS;
try {
  selected = window.localStorage.getItem(KEY) || ALL_TENANTS;
} catch {
  /* private window or blocked storage: start on all tenants */
}
const listeners = new Set<() => void>();

export function setSelectedTenant(name: string): void {
  selected = name;
  try {
    window.localStorage.setItem(KEY, name);
  } catch {
    /* the choice just does not survive a reload */
  }
  listeners.forEach((l) => l());
}

export function useSelectedTenant(): [string, (name: string) => void] {
  const [value, setValue] = useState(selected);
  useEffect(() => {
    const l = () => setValue(selected);
    listeners.add(l);
    l();
    return () => {
      listeners.delete(l);
    };
  }, []);
  return [value, setSelectedTenant];
}

// --- what a page needs to know ---

export interface QuotaLeft {
  /** The tenant's quota for the kind, undefined when it sets none. */
  limit: number | undefined;
  used: number;
  /** limit - used, never below zero; undefined when there is no limit. */
  left: number | undefined;
}

export interface TenantScope {
  loading: boolean;
  /** True for a user who reaches the console only through a tenant. */
  isTenantUser: boolean;
  /** All the tenants the BFF returned: the caller's own for a tenant user, every tenant for a platform admin. */
  tenants: Tenant[];
  /** The tenants the switcher currently shows. */
  visible: Tenant[];
  selected: string;
  /** Whether a namespace belongs to what the caller is looking at. */
  inScope: (namespace: string) => boolean;
  /** Whether the caller may create, change or delete in the namespace. */
  canWrite: (namespace: string) => boolean;
  /** Whether the caller may create anything at all (hides the create buttons of a viewer). */
  canWriteAnywhere: boolean;
  /** The quota left of the chosen tenant (the only one, or the first admin tenant when all are shown). */
  quotaFor: (kind: keyof TenantCounts) => QuotaLeft;
}

export function useTenantScope(): TenantScope {
  const [platform, platformLoading] = useAccessReview({
    group: 'vpc.rovs.ibm.com',
    resource: 'vpcnetworking',
    verb: 'get',
  });
  const [tenants, setTenants] = useState<Tenant[]>([]);
  const [loaded, setLoaded] = useState(false);
  const [choice] = useSelectedTenant();

  useEffect(() => {
    let live = true;
    loadTenants().then((t) => {
      if (live) {
        setTenants(t);
        setLoaded(true);
      }
    });
    return () => {
      live = false;
    };
  }, []);

  const isTenantUser = !platformLoading && !platform && tenants.length > 0;
  const chosen = tenants.find((t) => t.name === choice);
  const visible = chosen ? [chosen] : tenants;
  const restricted = isTenantUser || (platform && !!chosen);
  const owner = (ns: string) => tenants.find((t) => (t.namespaces || []).includes(ns));

  const inScope = (ns: string) => !restricted || visible.some((t) => (t.namespaces || []).includes(ns));
  const canWrite = (ns: string) => {
    if (!isTenantUser) {
      return !platformLoading;
    }
    const t = owner(ns);
    return !!t && t.role === 'admin' && visible.includes(t);
  };
  const canWriteAnywhere = !isTenantUser ? !platformLoading : visible.some((t) => t.role === 'admin');

  const quotaFor = (kind: keyof TenantCounts): QuotaLeft => {
    const t = visible.find((x) => x.role === 'admin') ?? visible[0];
    const limit = t?.quota?.[kind];
    const used = t?.used?.[kind] ?? 0;
    return { limit, used, left: limit === undefined || limit === null ? undefined : Math.max(limit - used, 0) };
  };

  return {
    loading: platformLoading || !loaded,
    isTenantUser,
    tenants,
    visible,
    selected: choice,
    inScope,
    canWrite,
    canWriteAnywhere,
    quotaFor,
  };
}
