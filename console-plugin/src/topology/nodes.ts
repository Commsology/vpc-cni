import { NodeTypes } from 'reactflow';
import {
  VMNode,
  GatewayNode,
  FloatingIPNode,
  PARNode,
  NetworkNode,
  VMGroupNode,
  InternetNode,
  SubnetNode,
  VPCRouterNode,
  LoadBalancerNode,
} from './components';
import { NODE_TYPES, NodeType } from './types';

/** React Flow node type registry */
export const nodeTypes: NodeTypes = {
  [NODE_TYPES.VM]: VMNode as any,
  [NODE_TYPES.GATEWAY]: GatewayNode as any,
  [NODE_TYPES.FLOATING_IP]: FloatingIPNode as any,
  [NODE_TYPES.PAR]: PARNode as any,
  [NODE_TYPES.NETWORK]: NetworkNode as any,
  [NODE_TYPES.VM_GROUP]: VMGroupNode as any,
  [NODE_TYPES.INTERNET]: InternetNode as any,
  [NODE_TYPES.SUBNET]: SubnetNode as any,
  [NODE_TYPES.VPC_ROUTER]: VPCRouterNode as any,
  [NODE_TYPES.LOAD_BALANCER]: LoadBalancerNode as any,
};

/** Display labels for the filter toolbar */
export const NODE_TYPE_LABELS: Record<NodeType, string> = {
  [NODE_TYPES.VM]: 'VMs',
  [NODE_TYPES.GATEWAY]: 'Gateways',
  [NODE_TYPES.FLOATING_IP]: 'Floating IPs',
  [NODE_TYPES.PAR]: 'PARs',
  [NODE_TYPES.NETWORK]: 'Networks',
  [NODE_TYPES.VM_GROUP]: 'VMs',
  [NODE_TYPES.INTERNET]: 'Internet',
  [NODE_TYPES.SUBNET]: 'Subnets',
  [NODE_TYPES.VPC_ROUTER]: 'VPC Router',
  [NODE_TYPES.LOAD_BALANCER]: 'Load balancers',
};

/** Filterable leaf node types (shown in toolbar) */
export const FILTER_NODE_TYPES: NodeType[] = [
  NODE_TYPES.VM,
  NODE_TYPES.FLOATING_IP,
  NODE_TYPES.PAR,
];

export { NODE_TYPES };
