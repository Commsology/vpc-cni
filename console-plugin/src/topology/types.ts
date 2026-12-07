/** Shared types for the network topology diagram */

import { HealthState } from '../health/types';
import type { Management, MapGatewayHA, NetworkServices, SubnetSource } from '../api/topologyPath';

/**
 * A network's management label. `pod` is the cluster pod network (interfaces
 * with no network key); `other` holds VMs whose networks the map does not list.
 */
export type NetworkManagement = Management | 'pod' | 'other';

/** The network type shown on the card badge. The resource type (CUDN/UDN) is in the details panel. */
export type NetworkTypeLabel = 'LocalNet' | 'Layer 2' | 'Pod' | 'Other';

// ── Node Types ──

export const NODE_TYPES = {
  VM: 'vm',
  GATEWAY: 'gateway',
  FLOATING_IP: 'floating-ip',
  PAR: 'par',
  NETWORK: 'network',
  VM_GROUP: 'vm-group',
  INTERNET: 'internet',
  SUBNET: 'vpc-subnet',
  VPC_ROUTER: 'vpc-router',
  LOAD_BALANCER: 'load-balancer',
} as const;

export type NodeType = (typeof NODE_TYPES)[keyof typeof NODE_TYPES];

// ── Node Data Interfaces ──

/** One direction of a VM's traffic, as the server wrote it. `none` has no dot. */
export interface VMLineData {
  state: HealthState | 'none';
  text: string;
}

export interface VMNodeData {
  nodeType: typeof NODE_TYPES.VM;
  name: string;
  namespace: string;
  stopped: boolean;            // no path; the card is dimmed
  state: HealthState | 'none'; // `none` = no path; no dot
  /** Stopped, Blocked, Warning, Not checked, Starting or OK. */
  stateWord: string;
  out: VMLineData;
  in: VMLineData;
}

export interface GatewayData {
  nodeType: typeof NODE_TYPES.GATEWAY;
  name: string;
  namespace: string;
  mode: 'Gateway' | 'Router';
  uplinkNetwork?: string;
  floatingIp?: string;
  parCidr?: string;
  networks: { name: string }[];
  connectedSubnetIds: string[];
  ha?: MapGatewayHA;
  state: HealthState;
  /** Warm or PilotLight while a Standby site holds the gateway back. */
  held?: string;
}

export interface FloatingIPData {
  nodeType: typeof NODE_TYPES.FLOATING_IP;
  address: string;
  gatewayName?: string;
}

export interface LoadBalancerData {
  nodeType: typeof NODE_TYPES.LOAD_BALANCER;
  name: string;
  namespace: string;
  exposure: string;
  address: string;
  memberCount: number;
  state: HealthState;
}

export interface PARData {
  nodeType: typeof NODE_TYPES.PAR;
  cidr: string;
  gatewayName?: string;
}

export interface RouteEntry {
  destination: string;
  nextHop?: string;
  action: string;
  zone?: string;
  priority?: number;
}

export type TopologyNodeData =
  | VMNodeData
  | GatewayData
  | FloatingIPData
  | PARData
  | LoadBalancerData
  | NetworkNodeData
  | VMGroupData
  | InternetData
  | SubnetNodeData
  | VPCRouterData;

// ── Selection ──

export interface SelectedResource {
  id: string;
  type: NodeType;
  data: TopologyNodeData;
  pathNodeIds: string[];
}

// ── Tiered layout node data ──

export interface NetworkNodeData {
  nodeType: typeof NODE_TYPES.NETWORK;
  networkId: string;
  name: string;
  kind: 'CUDN' | 'UDN' | 'Pod';
  topologyKind: 'localnet' | 'layer2';
  management: NetworkManagement;
  provisioned: boolean;
  vmCount: number;
  isUplink: boolean;
  state: HealthState;        // the network's own state
  rollupState: HealthState;  // own + worst VM, for a network this tool manages
  stateCounts: Partial<Record<HealthState, number>>; // each VM under the card; `none` is not counted
  typeLabel: NetworkTypeLabel;
  vlan: string;              // '' = no VLAN
  subnetName: string;
  subnetSource: SubnetSource;
  cidr?: string;
  gatewayName: string;       // '' = no gateway (Layer 2 only)
  services?: NetworkServices; // absent = no gateway serves the network
}

export interface VMGroupData {
  nodeType: typeof NODE_TYPES.VM_GROUP;
  networkId: string;
  total: number;
  counts: Partial<Record<HealthState, number>>;
  expanded: boolean;
  page: number;
  pageCount: number;
  rollupState: HealthState;
  onPageChange: (networkId: string, page: number) => void;
}

export interface InternetData {
  nodeType: typeof NODE_TYPES.INTERNET;
}

export interface SubnetNodeData {
  nodeType: typeof NODE_TYPES.SUBNET;
  subnetModelId: string;
  name: string;
  subnetId?: string;
  cidr?: string;
  publicGatewayId?: string;   // '' = none attached; undefined = unknown (VPC data unavailable)
  publicGatewayName?: string;
  networkAclName?: string;
  rollupState: HealthState;
}

export interface VPCRouterData {
  nodeType: typeof NODE_TYPES.VPC_ROUTER;
}

// ── Tier layout constants (single source of truth for dimensions) ──

export const TIER = {
  cardWidth: 280,
  networkCardHeight: 130,
  networksPerRow: 6,
  columnGap: 48,
  tierGap: 96,
  externalHeight: 44,
  gatewayHeight: 150,
  /** Extra card height for the two pod rows of a high availability gateway. */
  gatewayHaExtra: 50,
  vmCardWidth: 220,
  vmCardHeight: 84,
  vmGridColumns: 1, // a 220px VM card fits one per 280px network column
  vmGridGapX: 12,
  vmGridGapY: 10,
  vmGroupThreshold: 6,
  vmPageSize: 12,
  groupHeaderHeight: 76, // two rows of state counts plus the click line
  workloadGap: 48,
  rowGap: 64,
  fipWidth: 170,
  lbWidth: 200,
  fipHeight: 36,
  parWidth: 180,
  parHeight: 36,
  internetWidth: 140,
  internetHeight: 44,
  subnetCardHeight: 84,
  chainGap: 40,
  routerWidth: 240,
  routerHeight: 64,
} as const;
