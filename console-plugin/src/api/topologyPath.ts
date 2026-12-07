import { useEffect, useRef, useState } from 'react';
import { apiClient } from './client';
import type { ApiError } from './types';

/**
 * Wire types for GET /api/v1/topology/map and /topology/vm-path. They mirror
 * cmd/bff/internal/model/topology_path.go; the JSON tags are lowerCamel.
 */

/**
 * A check result. `broken` is a fault, shown as "Blocked". `warning` means
 * traffic passes inside the cluster but has no way out to the internet, which
 * can be intended. `not-checked` and `none` are not faults.
 */
export type HopState = 'ok' | 'broken' | 'warning' | 'not-checked' | 'none';

export type Management = 'managed' | 'managed-adopted' | 'not-managed' | 'layer2';

export interface Hop {
  kind: string;
  name: string;
  state: HopState;
  reason: string;
  /** Empty when no page manages this hop. */
  link: string;
}

export interface InboundEntry {
  via: string;
  protocol: string;
  port: string;
  state: HopState;
  reason: string;
}

export interface InterfacePath {
  interface: string;
  networkKey: string;
  networkName: string;
  networkKind: string;
  /** Empty on the cluster pod network interface, which has no network object. */
  management: Management | '';
  outbound: Hop[];
  inbound: Hop[];
  inboundEntries: InboundEntry[];
  /** One hop per load balancer listener that sends to this interface. */
  loadBalancers?: Hop[];
  state: HopState;
}

export interface VMPath {
  namespace: string;
  name: string;
  state: HopState;
  summary: string;
  interfaces: InterfacePath[];
  vpcError?: string;
  /** The server has no VPC data yet; VPC hops are not checked. Ask again shortly. */
  vpcPending?: boolean;
  /** RFC3339: when the VPC data used was fetched. */
  vpcFetchedAt?: string;
}

export interface MapNetwork {
  key: string;
  name: string;
  namespace: string;
  kind: string;
  topology: string;
  management: Management;
  state: HopState;
  subnetId: string;
  /** From the VPC subnet when known. */
  cidr: string;
  /** "" = no VLAN. */
  vlan: string;
  subnetName: string;
  subnetSource: SubnetSource;
  /** "" = no gateway. Layer2 networks only. */
  gatewayName: string;
  /** What the serving gateway does here; absent when no gateway serves the network. */
  services?: NetworkServices;
}

/** DHCP and DNS on a network, each "on" or "off". */
export interface NetworkServices {
  dhcp: 'on' | 'off';
  dns: 'on' | 'off';
}

/** Where the VPC subnet of a network was found. */
export type SubnetSource = 'managed' | 'seen-through-vms' | 'several' | 'not-found' | 'no-vms' | '';

/** One direction of a VM's traffic. The server writes the text; the page shows it as given. */
export interface MapVMLine {
  state: HopState;
  text: string;
}

export interface MapVMInterface {
  name: string;
  networkKey: string;
  ip: string;
  mac: string;
}

export interface MapVM {
  namespace: string;
  name: string;
  state: HopState;
  running: boolean;
  interfaces: MapVMInterface[];
  /** Older servers send no out or in line; the page then shows no dot and no text. */
  out?: MapVMLine;
  in?: MapVMLine;
}

export interface MapGatewayMember {
  index: number;
  nodeName?: string;
  role: string;
  ready: boolean;
}

/** The router pod pair of a high availability gateway. */
export interface MapGatewayHA {
  activeMember: number;
  standbyReady: boolean;
  members: MapGatewayMember[];
}

export interface MapGateway {
  namespace: string;
  name: string;
  state: HopState;
  networkKeys: string[];
  uplinkNetworkKey: string;
  floatingIp: string;
  parCidr: string;
  ha?: MapGatewayHA;
  /** Warm or PilotLight while a Standby site holds the gateway back. */
  siteHold?: string;
}

/** A VPCLoadBalancer. memberVMs are "<namespace>/<name>". */
export interface MapLoadBalancer {
  namespace: string;
  name: string;
  exposure: string;
  state: HopState;
  address: string;
  gateway?: string; // the gateway (same namespace) of a gateway load balancer
  memberVMs: string[];
}

export interface MapSubnet {
  id: string;
  name: string;
  cidr: string;
  publicGatewayName: string;
  networkAclName: string;
}

export interface MapInternet {
  floatingIps: string[];
  pars: string[];
}

export interface TopologyMap {
  networks: MapNetwork[];
  vms: MapVM[];
  gateways: MapGateway[];
  loadBalancers?: MapLoadBalancer[];
  subnets: MapSubnet[];
  internet: MapInternet;
  vpcError?: string;
  /** The server has no VPC data yet; VPC hops are not checked. Ask again shortly. */
  vpcPending?: boolean;
  /** RFC3339: when the VPC data used was fetched. */
  vpcFetchedAt?: string;
}

const POLL_INTERVAL_MS = 30000;

/** How soon to ask again when the server answers vpcPending (its VPC data is still loading). */
export const VPC_PENDING_RETRY_MS = 2000;

/** The map backs off on repeated pending answers, then leaves it to the 30-second poll. */
const MAP_PENDING_RETRIES_MS = [2000, 4000, 8000];

/** Thrown by fetchVMPath when the BFF answers 404: the VM does not exist. */
export class VMNotFoundError extends Error {
  constructor(message: string) {
    super(message);
    this.name = 'VMNotFoundError';
  }
}

export const NO_ACCESS_MESSAGE = 'You do not have access to VPC networking.';

/** A message an admin can act on: no access, a server fault, or the BFF's own message. */
export function describeError(error: ApiError | undefined, fallback: string): string {
  if (!error) return fallback;
  if (error.code === 'FORBIDDEN' || error.code === 'UNAUTHORIZED' || error.status === 401 || error.status === 403) {
    return NO_ACCESS_MESSAGE;
  }
  if (error.status !== undefined && error.status >= 500) {
    return `The VPC networking service failed (HTTP ${error.status}). Try again in a moment.`;
  }
  return error.message || fallback;
}

/** Throws the BFF error message when the path cannot be read. */
export async function fetchVMPath(namespace: string, name: string, refresh = false): Promise<VMPath> {
  const response = await apiClient.getVMPath(namespace, name, refresh);
  if (response.error?.code === 'NOT_FOUND') {
    throw new VMNotFoundError(response.error.message);
  }
  if (response.error || !response.data) {
    throw new Error(describeError(response.error, 'Failed to load the VM path'));
  }
  return response.data;
}

interface TopologyMapState {
  data?: TopologyMap;
  loading: boolean;
  error?: string;
}

/**
 * Loads the topology map and polls it every 30 seconds. A change of
 * `refreshNonce` fetches once with refresh=true, which skips the BFF's cache
 * of VPC data; polls and resumes never do. A failed poll keeps the last good map. While
 * `paused` it neither fetches nor polls; it fetches again when resumed. A map
 * marked vpcPending is fetched again, from the cache, after 2, 4, then 8
 * seconds; after that the 30-second poll carries on. An answer to a load that
 * a newer load has overtaken is dropped.
 */
export function useTopologyMap(refreshNonce: number, paused = false): TopologyMapState {
  const [state, setState] = useState<TopologyMapState>({ loading: true });
  // The nonce whose refresh=true has been sent; a resume after a pause must not send it again.
  const sentNonce = useRef(0);

  useEffect(() => {
    if (paused) return undefined;
    let cancelled = false;
    let latest = 0;
    let pendingAnswers = 0;
    let retry: ReturnType<typeof setTimeout> | undefined;
    const load = async (refresh: boolean) => {
      const request = ++latest;
      clearTimeout(retry);
      retry = undefined;
      const response = await apiClient.getTopologyMap(refresh);
      if (cancelled || request !== latest) return;
      if (response.error || !response.data) {
        setState((prev) => ({ ...prev, loading: false, error: describeError(response.error, 'Failed to load the topology') }));
        return;
      }
      setState({ data: response.data, loading: false });
      pendingAnswers = response.data.vpcPending ? pendingAnswers + 1 : 0;
      const delay = MAP_PENDING_RETRIES_MS[pendingAnswers - 1];
      if (delay !== undefined) {
        retry = setTimeout(() => {
          if (!cancelled) load(false);
        }, delay);
      }
    };
    load(refreshNonce !== sentNonce.current);
    sentNonce.current = refreshNonce;
    const timer = setInterval(() => load(false), POLL_INTERVAL_MS);
    return () => {
      cancelled = true;
      clearInterval(timer);
      clearTimeout(retry);
    };
  }, [refreshNonce, paused]);

  return state;
}
