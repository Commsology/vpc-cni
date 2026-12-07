import React, { useState, useEffect, useMemo, useCallback } from 'react';
import {
  Modal,
  ModalVariant,
  Wizard,
  WizardStep,
  Card,
  CardBody,
  CardTitle,
  Gallery,
  GalleryItem,
  Form,
  FormGroup,
  TextInput,
  FormSelect,
  FormSelectOption,
  Alert,
  DescriptionList,
  DescriptionListGroup,
  DescriptionListTerm,
  DescriptionListDescription,
  Label,
  Spinner,
  Title,
  Text,
  TextVariants,
  Divider,
  FormHelperText,
  HelperText,
  HelperTextItem,
  ExpandableSection,
  Checkbox,
  TextInputGroup,
  TextInputGroupMain,
  Button,
  Switch,
  ToggleGroup,
  ToggleGroupItem,
} from '@patternfly/react-core';
import { useNetworkTypes, useVPCs, useZones, useSecurityGroups, useNetworkACLs, usePublicGateways, useAddressPrefixes, useNetworkGateways, useSubnets } from '../api/hooks';
import { apiClient } from '../api/client';
import { NetworkCombination, NetworkTier, CreateNetworkRequest, NamespaceInfo, NetworkDefinition } from '../api/types';
import TierBadge from './TierBadge';
import IPModeInfoAlert from './IPModeInfoAlert';
import { parseCIDR, cidrFitsAnyPrefix, cidrsOverlap, isValidCidr } from '../validation/cidr';

export function subnetSourceToRequest(
  mode: 'create' | 'existing',
  cidr: string,
  existingSubnetId: string,
): { cidr?: string; existing_subnet_id?: string } {
  return mode === 'existing' ? { existing_subnet_id: existingSubnetId } : { cidr };
}

interface NetworkCreationWizardProps {
  isOpen: boolean;
  onClose: () => void;
  onCreated: () => void;
}

const tierLabels: Record<NetworkTier, string> = { recommended: 'Recommended', advanced: 'Advanced', expert: 'Expert' };

const ipModeLabels: Record<string, string> = {
  static_reserved: 'Static Reserved IP',
  dhcp: 'DHCP',
  none: 'Manual',
};

const selectedBorder = '2px solid var(--pf-v5-global--primary-color--100)';

const NetworkCreationWizard: React.FC<NetworkCreationWizardProps> = ({ isOpen, onClose, onCreated }) => {
  const { networkTypes, loading: typesLoading } = useNetworkTypes();
  const { vpcs } = useVPCs();
  const { zones } = useZones();
  const { securityGroups } = useSecurityGroups();
  const { networkAcls } = useNetworkACLs();

  // One-time snapshot of existing networks for VLAN conflict detection (no polling)
  const [networks, setNetworks] = useState<NetworkDefinition[] | null>(null);
  useEffect(() => {
    if (!isOpen) return;
    Promise.all([apiClient.listCUDNs(), apiClient.listUDNs()]).then(([cudnResp, udnResp]) => {
      const all: NetworkDefinition[] = [];
      if (cudnResp.data) all.push(...cudnResp.data);
      if (udnResp.data) all.push(...udnResp.data);
      setNetworks(all);
    }).catch(() => {});
  }, [isOpen]);

  // Compute VLAN IDs already in use by existing networks
  const usedVlanIds = useMemo(() => {
    const ids = new Set<number>();
    (networks || []).forEach((n) => {
      const parsed = parseInt(n.vlan_id || '', 10);
      if (!isNaN(parsed)) ids.add(parsed);
    });
    return ids;
  }, [networks]);

  // Suggest the next available VLAN ID starting from 100
  const suggestedVlanId = useMemo(() => {
    for (let i = 100; i <= 4094; i++) {
      if (!usedVlanIds.has(i)) return i;
    }
    return 1;
  }, [usedVlanIds]);

  // Top-level wizard path
  type WizardPath = 'localnet' | 'layer2' | 'advanced';
  const [wizardPath, setWizardPath] = useState<WizardPath | null>(null);

  // Guided flow state (Step 1 — used by advanced path and for selectedCombination derivation)
  const [selectedTopology, setSelectedTopology] = useState<'LocalNet' | 'Layer2' | null>(null);
  const [selectedScope, setSelectedScope] = useState<'ClusterUserDefinedNetwork' | 'UserDefinedNetwork' | null>(null);
  const [selectedRole, setSelectedRole] = useState<'Primary' | 'Secondary' | null>(null);
  const [advancedExpanded, setAdvancedExpanded] = useState(false);

  // Gateway step state (Layer 2 path only)
  const [gatewayOption, setGatewayOption] = useState<'none' | 'new' | 'existing'>('none');
  const [gatewayName, setGatewayName] = useState('');
  const [gatewayNamespace, setGatewayNamespace] = useState('default');
  const [gatewayMode, setGatewayMode] = useState<'Gateway' | 'Router'>('Router');
  const [gatewayUplinkNetwork, setGatewayUplinkNetwork] = useState('');
  const [gatewayUplinkIsNew, setGatewayUplinkIsNew] = useState(false);
  const [gatewayFipEnabled, setGatewayFipEnabled] = useState(false);
  const [gatewayParEnabled, setGatewayParEnabled] = useState(false);
  const [gatewayParPrefixLength, setGatewayParPrefixLength] = useState(29);
  const [gatewayRouterAddress, setGatewayRouterAddress] = useState('');
  const [gatewayDhcpEnabled, setGatewayDhcpEnabled] = useState(true);
  const [existingGatewayName, setExistingGatewayName] = useState('');
  const [existingGatewayNamespace, setExistingGatewayNamespace] = useState('');

  // Uplink LocalNet VPC config (when creating new uplink inline)
  const [uplinkName, setUplinkName] = useState('');
  const [uplinkVpcId, setUplinkVpcId] = useState('');
  const [uplinkZone, setUplinkZone] = useState('');
  const [uplinkCidr, setUplinkCidr] = useState('');
  const [uplinkVlanId, setUplinkVlanId] = useState('');
  const [uplinkSecurityGroupIds, setUplinkSecurityGroupIds] = useState<string[]>([]);
  const [uplinkAclId, setUplinkAclId] = useState('');

  // Fetch existing gateways for the "existing gateway" dropdown
  const { networkGateways: existingGateways } = useNetworkGateways();

  // Fetch existing LocalNet networks for uplink dropdown
  const localNetNetworks = useMemo(() => {
    return (networks || []).filter((n) => n.topology === 'LocalNet');
  }, [networks]);

  // Step 2 state
  const [name, setName] = useState('');
  const [namespace, setNamespace] = useState('');
  const [targetNamespaces, setTargetNamespaces] = useState<string[]>([]);
  const [nsFilter, setNsFilter] = useState('');

  // Fetch available namespaces with primary label info from BFF
  const [allNamespaceInfos, setAllNamespaceInfos] = useState<NamespaceInfo[]>([]);
  const [newNamespaceName, setNewNamespaceName] = useState('');
  const [createNewNs, setCreateNewNs] = useState(false);
  useEffect(() => {
    if (!isOpen) return;
    apiClient.listNamespaces().then((resp) => {
      if (resp.data) {
        const filtered = resp.data
          .filter((ns) => !ns.name.startsWith('openshift-') && !ns.name.startsWith('kube-'))
          .sort((a, b) => a.name.localeCompare(b.name));
        setAllNamespaceInfos(filtered);
      }
    }).catch(() => setAllNamespaceInfos([]));
  }, [isOpen]);
  const allNamespaces = allNamespaceInfos.map((ns) => ns.name);

  // Step 3 state (VPC config)
  const [vpcId, setVpcId] = useState('');
  const [zone, setZone] = useState('');
  const [cidr, setCidr] = useState('');
  const [vlanId, setVlanId] = useState('');
  const [securityGroupIds, setSecurityGroupIds] = useState<string[]>([]);
  const [aclId, setAclId] = useState('');
  const [publicGatewayId, setPublicGatewayId] = useState('');
  const [createPrefix, setCreatePrefix] = useState(false);
  const [subnetSource, setSubnetSource] = useState<'create' | 'existing'>('create');
  const [existingSubnetId, setExistingSubnetId] = useState('');

  // Fetch address prefixes for the selected VPC
  const { addressPrefixes, loading: prefixesLoading } = useAddressPrefixes(vpcId || undefined);
  const { publicGateways } = usePublicGateways(vpcId || undefined);
  const { subnets: availableSubnets, loading: subnetsLoading } = useSubnets(vpcId || undefined);

  // Submit state
  const [isCreating, setIsCreating] = useState(false);
  const [createError, setCreateError] = useState<string | null>(null);

  const combinations = networkTypes?.combinations || [];

  // Derive available scopes and roles from the combinations returned by the BFF
  const availableScopes = useMemo(() => {
    if (!selectedTopology) return [] as string[];
    return [...new Set(combinations.filter((c) => c.topology === selectedTopology).map((c) => c.scope))];
  }, [selectedTopology, combinations]);

  const availableRoles = useMemo(() => {
    if (!selectedTopology || !selectedScope) return [] as string[];
    return [...new Set(combinations.filter((c) => c.topology === selectedTopology && c.scope === selectedScope).map((c) => c.role))];
  }, [selectedTopology, selectedScope, combinations]);

  // Auto-select scope when only one option available
  useEffect(() => {
    if (availableScopes.length === 1 && selectedScope !== availableScopes[0]) {
      setSelectedScope(availableScopes[0] as 'ClusterUserDefinedNetwork' | 'UserDefinedNetwork');
    }
  }, [availableScopes, selectedScope]);

  // Auto-select role when only one option available
  useEffect(() => {
    if (availableRoles.length === 1 && selectedRole !== availableRoles[0]) {
      setSelectedRole(availableRoles[0] as 'Primary' | 'Secondary');
    }
  }, [availableRoles, selectedRole]);

  // Derive selected combination from guided flow choices
  const selectedCombination = useMemo(() => {
    if (!selectedTopology || !selectedScope || !selectedRole) return null;
    return combinations.find(
      (c) => c.topology === selectedTopology && c.scope === selectedScope && c.role === selectedRole,
    ) || null;
  }, [selectedTopology, selectedScope, selectedRole, combinations]);

  // Group combinations by tier for advanced card grid
  const grouped = useMemo(() => {
    const groups: Record<NetworkTier, NetworkCombination[]> = {
      recommended: [],
      advanced: [],
      expert: [],
    };
    combinations.forEach((c) => {
      if (groups[c.tier]) groups[c.tier].push(c);
    });
    return groups;
  }, [combinations]);

  // Guided flow handlers with cascading reset
  const handleTopologySelect = useCallback((topology: 'LocalNet' | 'Layer2') => {
    setSelectedTopology(topology);
    setSelectedScope(null);
    setSelectedRole(null);
  }, []);

  const handleScopeSelect = useCallback((scope: 'ClusterUserDefinedNetwork' | 'UserDefinedNetwork') => {
    setSelectedScope(scope);
    setSelectedRole(null);
  }, []);

  const handleRoleSelect = useCallback((role: 'Primary' | 'Secondary') => {
    setSelectedRole(role);
  }, []);

  // Top-level path selection handlers
  const handlePathSelect = useCallback((path: WizardPath) => {
    setWizardPath(path);
    if (path === 'localnet') {
      setSelectedTopology('LocalNet');
      setSelectedScope('ClusterUserDefinedNetwork');
      setSelectedRole('Secondary');
      setAdvancedExpanded(false);
    } else if (path === 'layer2') {
      setSelectedTopology('Layer2');
      setSelectedScope('ClusterUserDefinedNetwork');
      setSelectedRole('Secondary');
      setAdvancedExpanded(false);
    } else if (path === 'advanced') {
      // Reset guided flow so user starts fresh
      setSelectedTopology(null);
      setSelectedScope(null);
      setSelectedRole(null);
      setAdvancedExpanded(true);
    }
  }, []);

  // Advanced card click sets all 3 guided states at once (bidirectional sync)
  const handleCardSelect = useCallback((combo: NetworkCombination) => {
    setSelectedTopology(combo.topology);
    setSelectedScope(combo.scope);
    setSelectedRole(combo.role);
  }, []);

  const resetForm = () => {
    setWizardPath(null);
    setSelectedTopology(null);
    setSelectedScope(null);
    setSelectedRole(null);
    setAdvancedExpanded(false);
    setName('');
    setNamespace('');
    setTargetNamespaces([]);
    setNsFilter('');
    setNewNamespaceName('');
    setCreateNewNs(false);
    setVpcId('');
    setZone('');
    setCidr('');
    setVlanId('');
    setSecurityGroupIds([]);
    setAclId('');
    setCreatePrefix(false);
    setSubnetSource('create');
    setExistingSubnetId('');
    setIsCreating(false);
    setCreateError(null);
    // Gateway state
    setGatewayOption('none');
    setGatewayName('');
    setGatewayNamespace('default');
    setGatewayMode('Router');
    setGatewayUplinkNetwork('');
    setGatewayUplinkIsNew(false);
    setGatewayFipEnabled(false);
    setGatewayParEnabled(false);
    setGatewayParPrefixLength(29);
    setGatewayRouterAddress('');
    setGatewayDhcpEnabled(true);
    setExistingGatewayName('');
    setExistingGatewayNamespace('');
    // Uplink state
    setUplinkName('');
    setUplinkVpcId('');
    setUplinkZone('');
    setUplinkCidr('');
    setUplinkVlanId('');
    setUplinkSecurityGroupIds([]);
    setUplinkAclId('');
  };

  const handleClose = () => {
    resetForm();
    onClose();
  };

  const handleCreate = async () => {
    if (!selectedCombination || !name) return;
    setIsCreating(true);
    setCreateError(null);

    try {
      // For Primary networks: create new namespaces with the required label
      const isPrimary = selectedCombination.role === 'Primary';
      let effectiveNamespace = namespace;

      if (isPrimary) {
        // UDN with "create new namespace" flow
        if (selectedCombination.scope === 'UserDefinedNetwork' && createNewNs && newNamespaceName) {
          const nsResp = await apiClient.createNamespace({
            name: newNamespaceName,
            labels: { 'k8s.ovn.org/primary-user-defined-network': '' },
          });
          if (nsResp.error) {
            setIsCreating(false);
            setCreateError(`Failed to create namespace: ${nsResp.error.message}`);
            return;
          }
          effectiveNamespace = newNamespaceName;
        }

        // CUDN: create any target namespaces that don't exist yet (they were added via "Create new")
        if (selectedCombination.scope === 'ClusterUserDefinedNetwork') {
          const newNs = targetNamespaces.filter((ns) => !allNamespaces.includes(ns));
          for (const ns of newNs) {
            const nsResp = await apiClient.createNamespace({
              name: ns,
              labels: { 'k8s.ovn.org/primary-user-defined-network': '' },
            });
            if (nsResp.error) {
              setIsCreating(false);
              setCreateError(`Failed to create namespace "${ns}": ${nsResp.error.message}`);
              return;
            }
          }
        }
      }

      // Create VPC address prefix first if user opted in (only applicable when creating a new subnet)
      if (createPrefix && subnetSource === 'create' && selectedCombination.requires_vpc && cidr && zone) {
        const prefixResp = await apiClient.createAddressPrefix({
          vpcId: vpcId,
          cidr: cidr,
          zone: zone,
          name: `${name}-prefix`,
        });
        if (prefixResp.error) {
          setIsCreating(false);
          setCreateError(`Failed to create address prefix: ${prefixResp.error.message}`);
          return;
        }
      }

      const req: CreateNetworkRequest = {
        name,
        topology: selectedCombination.topology,
        role: selectedCombination.role,
      };

      if (selectedCombination.scope === 'UserDefinedNetwork') {
        req.namespace = effectiveNamespace;
      }

      if (selectedCombination.scope === 'ClusterUserDefinedNetwork') {
        req.target_namespaces = targetNamespaces;
      }

      if (selectedCombination.requires_vpc) {
        req.vpc_id = vpcId;
        req.zone = zone;
        req.vlan_id = vlanId;
        Object.assign(req, subnetSourceToRequest(subnetSource, cidr, existingSubnetId));
        if (subnetSource === 'create') {
          if (securityGroupIds.length > 0) {
            req.security_group_ids = securityGroupIds.join(',');
          }
          if (aclId) {
            req.acl_id = aclId;
          }
          if (publicGatewayId) {
            req.public_gateway_id = publicGatewayId;
          }
        }
      } else if (cidr) {
        // Non-VPC network with a CIDR (e.g. Layer2 Primary needs subnets in CRD)
        req.cidr = cidr;
      }

      const response = selectedCombination.scope === 'UserDefinedNetwork'
        ? await apiClient.createUDN(req)
        : await apiClient.createCUDN(req);

      if (response.error) {
        setIsCreating(false);
        const msg = response.error.message || response.error.code || 'Creation failed';
        setCreateError(typeof msg === 'string' ? msg : JSON.stringify(msg));
        return;
      }

      // Gateway creation/patching (Layer 2 path only)
      if (wizardPath === 'layer2' && gatewayOption !== 'none') {
        if (gatewayOption === 'new') {
          // If creating a new uplink LocalNet, do that first
          let uplinkNetworkName = gatewayUplinkNetwork;
          if (gatewayMode === 'Gateway' && gatewayUplinkIsNew && uplinkName) {
            const uplinkReq: CreateNetworkRequest = {
              name: uplinkName,
              topology: 'LocalNet',
              role: 'Secondary',
              vpc_id: uplinkVpcId,
              zone: uplinkZone,
              cidr: uplinkCidr,
              vlan_id: uplinkVlanId,
              target_namespaces: [gatewayNamespace],
            };
            if (uplinkSecurityGroupIds.length > 0) {
              uplinkReq.security_group_ids = uplinkSecurityGroupIds.join(',');
            }
            if (uplinkAclId) {
              uplinkReq.acl_id = uplinkAclId;
            }
            const uplinkResp = await apiClient.createCUDN(uplinkReq);
            if (uplinkResp.error) {
              setIsCreating(false);
              setCreateError(`Network "${name}" created, but uplink LocalNet "${uplinkName}" failed: ${uplinkResp.error.message}. Create the uplink manually and attach a gateway separately.`);
              return;
            }
            uplinkNetworkName = uplinkName;
          }

          // Build gateway spec
          const gwSpec: Record<string, unknown> = {
            networks: [{
              name,
              kind: 'ClusterUserDefinedNetwork',
              address: gatewayRouterAddress,
            }],
          };

          if (gatewayMode === 'Gateway' && uplinkNetworkName) {
            gwSpec.uplink = {
              network: uplinkNetworkName,
              ...(gatewayFipEnabled ? { floatingIP: { enabled: true } } : {}),
              ...(gatewayParEnabled ? { publicAddressRange: { enabled: true, prefixLength: gatewayParPrefixLength } } : {}),
            };
          }

          if (gatewayDhcpEnabled) {
            gwSpec.dhcp = { enabled: true };
          }

          const gwResp = await apiClient.createNetworkGateway({
            name: gatewayName,
            namespace: gatewayNamespace,
            spec: gwSpec,
          });
          if (gwResp.error) {
            setIsCreating(false);
            setCreateError(`Network "${name}" created successfully, but gateway "${gatewayName}" failed: ${gwResp.error.message}. You can create the gateway manually.`);
            return;
          }
        } else if (gatewayOption === 'existing') {
          // Patch existing gateway to add this network
          const patchResp = await apiClient.addNetworkToGateway(
            existingGatewayName,
            existingGatewayNamespace,
            {
              name,
              kind: 'ClusterUserDefinedNetwork',
              address: gatewayRouterAddress,
            },
          );
          if (patchResp.error) {
            setIsCreating(false);
            setCreateError(`Network "${name}" created successfully, but adding to gateway "${existingGatewayName}" failed: ${patchResp.error.message}. You can add the network to the gateway manually.`);
            return;
          }
        }
      }

      setIsCreating(false);
      resetForm();
      onCreated();
    } catch (e) {
      setIsCreating(false);
      if (e instanceof Error) {
        setCreateError(e.message);
      } else if (typeof e === 'string') {
        setCreateError(e);
      } else {
        try {
          setCreateError(JSON.stringify(e));
        } catch {
          setCreateError('An unexpected error occurred');
        }
      }
    }
  };

  const isNameValid = name.length > 0 && /^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/.test(name);
  const isNewNsNameValid = !createNewNs || (newNamespaceName.length > 0 && /^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/.test(newNamespaceName));
  const isNamespaceValid = selectedCombination?.scope !== 'UserDefinedNetwork' || (createNewNs ? newNamespaceName.length > 0 : namespace.length > 0);
  // Layer2 Primary requires a CIDR (subnets are mandatory in the CRD) and Step 3 (VPC Config) is hidden
  const needsCidrInStep2 = selectedCombination && !selectedCombination.requires_vpc && selectedCombination.role === 'Primary';
  const isCidrValidForStep2 = !needsCidrInStep2 || cidr.length > 0;
  const areTargetsValid = selectedCombination?.scope !== 'ClusterUserDefinedNetwork' || targetNamespaces.length > 0;
  const isStep2Valid = isNameValid && isNamespaceValid && isNewNsNameValid && isCidrValidForStep2 && areTargetsValid;

  // CIDR must fit within a VPC address prefix unless the user opted to create one
  const cidrFitsPrefix = subnetSource === 'existing' || !addressPrefixes?.length || createPrefix || cidrFitsAnyPrefix(cidr, addressPrefixes);
  const cidrOutsidePrefix = subnetSource === 'create' && cidr.length > 0 && addressPrefixes && addressPrefixes.length > 0 && !cidrFitsAnyPrefix(cidr, addressPrefixes);

  // Non-blocking warning: does the requested CIDR overlap an existing subnet in this VPC?
  const overlappingSubnet = useMemo(() => {
    if (subnetSource !== 'create' || !parseCIDR(cidr)) return null;
    return (availableSubnets || []).find((s) => s.ipv4CidrBlock && cidrsOverlap(cidr, s.ipv4CidrBlock)) || null;
  }, [subnetSource, cidr, availableSubnets]);

  // VLAN ID validation
  const parsedVlanId = parseInt(vlanId, 10);
  const vlanIdValid = vlanId.length > 0 && !isNaN(parsedVlanId) && parsedVlanId >= 1 && parsedVlanId <= 4094;
  const vlanIdInUse = vlanIdValid && usedVlanIds.has(parsedVlanId);
  const vlanOk = vlanIdValid && !vlanIdInUse;

  const isStep3Valid = !selectedCombination?.requires_vpc || (
    vpcId.length > 0 && zone.length > 0 && vlanOk && (
      subnetSource === 'existing' ? existingSubnetId.length > 0 : cidr.length > 0 && cidrFitsPrefix
    )
  );

  // Uplink VLAN ID validation (inline "create new uplink" flow)
  const parsedUplinkVlanId = parseInt(uplinkVlanId, 10);
  const uplinkVlanIdValid = uplinkVlanId.length > 0 && !isNaN(parsedUplinkVlanId) && parsedUplinkVlanId >= 1 && parsedUplinkVlanId <= 4094;
  const uplinkVlanIdInUse = uplinkVlanIdValid && usedVlanIds.has(parsedUplinkVlanId);
  const uplinkVlanOk = uplinkVlanIdValid && !uplinkVlanIdInUse;

  // Gateway step validation
  const isGatewayNameValid = gatewayName.length > 0 && /^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/.test(gatewayName);
  const isGatewayStepValid = (() => {
    if (wizardPath !== 'layer2') return true; // not applicable
    if (gatewayOption === 'none') return true;
    if (gatewayOption === 'existing') {
      return existingGatewayName.length > 0 && existingGatewayNamespace.length > 0 && isValidCidr(gatewayRouterAddress);
    }
    // gatewayOption === 'new'
    if (!isGatewayNameValid || !isValidCidr(gatewayRouterAddress)) return false;
    if (gatewayMode === 'Gateway') {
      if (gatewayUplinkIsNew) {
        // Need uplink VPC config
        return uplinkName.length > 0 && uplinkVpcId.length > 0 && uplinkZone.length > 0 && uplinkCidr.length > 0 && uplinkVlanOk;
      }
      return gatewayUplinkNetwork.length > 0;
    }
    return true; // Router mode, no uplink needed
  })();

  if (!isOpen) return null;

  return (
    <Modal
      variant={ModalVariant.large}
      title="Create Network"
      isOpen={isOpen}
      onClose={handleClose}
      showClose
      hasNoBodyWrapper
    >
      {typesLoading ? (
        <div style={{ padding: '48px', textAlign: 'center' }}>
          <Spinner size="xl" />
        </div>
      ) : (
        <Wizard onClose={handleClose} height={500}>
          {/* Step 1: Select Network Type */}
          <WizardStep name="Select Type" id="select-type" footer={{ isNextDisabled: !selectedCombination }}>
            <div style={{ padding: '16px' }}>
              <Text component={TextVariants.p} style={{ marginBottom: '16px' }}>
                Choose the type of network to create.
              </Text>

              {/* Top-level path cards */}
              <div style={{ display: 'flex', gap: '16px', marginBottom: '24px' }}>
                <Card
                  isSelectable
                  isSelected={wizardPath === 'localnet'}
                  onClick={() => handlePathSelect('localnet')}
                  data-testid="path-localnet"
                  style={{
                    flex: 1,
                    cursor: 'pointer',
                    border: wizardPath === 'localnet' ? selectedBorder : undefined,
                  }}
                >
                  <CardTitle>
                    LocalNet
                  </CardTitle>
                  <CardBody>
                    <Text component={TextVariants.small}>
                      VPC-routable network. VMs get static reserved IPs backed by a VPC subnet.
                    </Text>
                    <div style={{ display: 'flex', gap: '8px', marginTop: '8px' }}>
                      <Label isCompact color="blue">Static Reserved IP</Label>
                      <Label isCompact color="purple">VPC</Label>
                      <Label isCompact color="green">Recommended</Label>
                    </div>
                  </CardBody>
                </Card>

                <Card
                  isSelectable
                  isSelected={wizardPath === 'layer2'}
                  onClick={() => handlePathSelect('layer2')}
                  data-testid="path-layer2"
                  style={{
                    flex: 1,
                    cursor: 'pointer',
                    border: wizardPath === 'layer2' ? selectedBorder : undefined,
                  }}
                >
                  <CardTitle>Layer 2 Secondary</CardTitle>
                  <CardBody>
                    <Text component={TextVariants.small}>
                      Cluster-internal OVN Layer 2 network with DHCP. Optionally attach a gateway for VPC or external routing.
                    </Text>
                    <div style={{ display: 'flex', gap: '8px', marginTop: '8px' }}>
                      <Label isCompact color="green">DHCP</Label>
                      <Label isCompact color="green">Recommended</Label>
                    </div>
                  </CardBody>
                </Card>

                <Card
                  isSelectable
                  isSelected={wizardPath === 'advanced'}
                  onClick={() => handlePathSelect('advanced')}
                  data-testid="path-advanced"
                  style={{
                    flex: 1,
                    cursor: 'pointer',
                    border: wizardPath === 'advanced' ? selectedBorder : undefined,
                  }}
                >
                  <CardTitle>I know what I need</CardTitle>
                  <CardBody>
                    <Text component={TextVariants.small}>
                      Show all network type combinations including UDN, Primary, and expert configurations.
                    </Text>
                    <div style={{ display: 'flex', gap: '8px', marginTop: '8px' }}>
                      <Label isCompact>Advanced</Label>
                    </div>
                  </CardBody>
                </Card>
              </div>

              {/* Advanced path: show guided flow + card grid */}
              {wizardPath === 'advanced' && (
                <>
                  {/* Q1: What kind of network connectivity? */}
                  <div data-testid="guided-q1" style={{ marginBottom: '24px' }}>
                    <Title headingLevel="h4" style={{ marginBottom: '8px' }}>
                      What kind of network connectivity?
                    </Title>
                    <div style={{ display: 'flex', gap: '16px' }}>
                      <Card
                        isSelectable
                        isSelected={selectedTopology === 'LocalNet'}
                        onClick={() => handleTopologySelect('LocalNet')}
                        data-testid="option-vpc-routable"
                        style={{
                          flex: 1,
                          cursor: 'pointer',
                          border: selectedTopology === 'LocalNet' ? selectedBorder : undefined,
                              }}
                      >
                        <CardTitle>
                          VPC-Routable
                        </CardTitle>
                        <CardBody>
                          <Text component={TextVariants.small}>
                            Backed by a VPC subnet. VMs get static reserved IPs. Requires VPC configuration.
                          </Text>
                          <Label isCompact color="blue" style={{ marginTop: '8px' }}>IP mode: Static Reserved</Label>
                        </CardBody>
                      </Card>
                      <Card
                        isSelectable
                        isSelected={selectedTopology === 'Layer2'}
                        onClick={() => handleTopologySelect('Layer2')}
                        data-testid="option-cluster-internal"
                        style={{
                          flex: 1,
                          cursor: 'pointer',
                          border: selectedTopology === 'Layer2' ? selectedBorder : undefined,
                        }}
                      >
                        <CardTitle>Cluster-Internal Only</CardTitle>
                        <CardBody>
                          <Text component={TextVariants.small}>
                            OVN Layer2 network. VMs get IPs via DHCP. No VPC resources needed.
                          </Text>
                          <Label isCompact color="green" style={{ marginTop: '8px' }}>IP mode: DHCP</Label>
                        </CardBody>
                      </Card>
                    </div>
                  </div>

                  {/* Q2: What scope? */}
                  {selectedTopology && (
                    <div data-testid="guided-q2" style={{ marginBottom: '24px' }}>
                      <Title headingLevel="h4" style={{ marginBottom: '8px' }}>
                        What scope?
                        {availableScopes.length === 1 && (
                          <Label isCompact color="blue" style={{ marginLeft: '8px' }}>Auto-selected</Label>
                        )}
                      </Title>
                      <div style={{ display: 'flex', gap: '16px' }}>
                        <Card
                          isSelectable
                          isSelected={selectedScope === 'ClusterUserDefinedNetwork'}
                          isDisabled={!availableScopes.includes('ClusterUserDefinedNetwork')}
                          onClick={() => availableScopes.includes('ClusterUserDefinedNetwork') && handleScopeSelect('ClusterUserDefinedNetwork')}
                          data-testid="option-cluster-wide"
                          style={{
                            flex: 1,
                            cursor: availableScopes.includes('ClusterUserDefinedNetwork') ? 'pointer' : 'not-allowed',
                            border: selectedScope === 'ClusterUserDefinedNetwork' ? selectedBorder : undefined,
                            opacity: availableScopes.includes('ClusterUserDefinedNetwork') ? 1 : 0.5,
                          }}
                        >
                          <CardTitle>Cluster-wide</CardTitle>
                          <CardBody>
                            <Text component={TextVariants.small}>
                              Available in all namespaces (ClusterUserDefinedNetwork).
                            </Text>
                          </CardBody>
                        </Card>
                        <Card
                          isSelectable
                          isSelected={selectedScope === 'UserDefinedNetwork'}
                          isDisabled={!availableScopes.includes('UserDefinedNetwork')}
                          onClick={() => availableScopes.includes('UserDefinedNetwork') && handleScopeSelect('UserDefinedNetwork')}
                          data-testid="option-namespace-scoped"
                          style={{
                            flex: 1,
                            cursor: availableScopes.includes('UserDefinedNetwork') ? 'pointer' : 'not-allowed',
                            border: selectedScope === 'UserDefinedNetwork' ? selectedBorder : undefined,
                            opacity: availableScopes.includes('UserDefinedNetwork') ? 1 : 0.5,
                          }}
                        >
                          <CardTitle>Namespace-scoped</CardTitle>
                          <CardBody>
                            <Text component={TextVariants.small}>
                              Isolated to a single namespace (UserDefinedNetwork).
                            </Text>
                            {!availableScopes.includes('UserDefinedNetwork') && selectedTopology === 'LocalNet' && (
                              <Text component={TextVariants.small} style={{ marginTop: '4px', fontStyle: 'italic' }}>
                                UDN does not support LocalNet topology.
                              </Text>
                            )}
                          </CardBody>
                        </Card>
                      </div>
                    </div>
                  )}

                  {/* Q3: What role? */}
                  {selectedScope && (
                    <div data-testid="guided-q3" style={{ marginBottom: '24px' }}>
                      <Title headingLevel="h4" style={{ marginBottom: '8px' }}>
                        What role?
                        {availableRoles.length === 1 && (
                          <Label isCompact color="blue" style={{ marginLeft: '8px' }}>Auto-selected</Label>
                        )}
                      </Title>
                      <div style={{ display: 'flex', gap: '16px' }}>
                        <Card
                          isSelectable
                          isSelected={selectedRole === 'Secondary'}
                          isDisabled={!availableRoles.includes('Secondary')}
                          onClick={() => availableRoles.includes('Secondary') && handleRoleSelect('Secondary')}
                          data-testid="option-secondary"
                          style={{
                            flex: 1,
                            cursor: availableRoles.includes('Secondary') ? 'pointer' : 'not-allowed',
                            border: selectedRole === 'Secondary' ? selectedBorder : undefined,
                            opacity: availableRoles.includes('Secondary') ? 1 : 0.5,
                          }}
                        >
                          <CardTitle>
                            <span>Secondary</span>{' '}
                            <Label color="green" isCompact>Recommended</Label>
                          </CardTitle>
                          <CardBody>
                            <Text component={TextVariants.small}>
                              Additional network alongside the default pod network.
                            </Text>
                          </CardBody>
                        </Card>
                        <Card
                          isSelectable
                          isSelected={selectedRole === 'Primary'}
                          isDisabled={!availableRoles.includes('Primary')}
                          onClick={() => availableRoles.includes('Primary') && handleRoleSelect('Primary')}
                          data-testid="option-primary"
                          style={{
                            flex: 1,
                            cursor: availableRoles.includes('Primary') ? 'pointer' : 'not-allowed',
                            border: selectedRole === 'Primary' ? selectedBorder : undefined,
                            opacity: availableRoles.includes('Primary') ? 1 : 0.5,
                          }}
                        >
                          <CardTitle>
                            <span>Primary</span>{' '}
                            <Label color="orange" isCompact>Caution</Label>
                          </CardTitle>
                          <CardBody>
                            <Text component={TextVariants.small}>
                              Replaces the default pod network. Affects all workloads in scope.
                            </Text>
                            {!availableRoles.includes('Primary') && (
                              <Text component={TextVariants.small} style={{ marginTop: '4px', fontStyle: 'italic' }}>
                                Not available for this topology/scope combination.
                              </Text>
                            )}
                          </CardBody>
                        </Card>
                      </div>
                      {selectedRole === 'Primary' && (
                        <Alert
                          variant="warning"
                          isInline
                          title="Primary networks replace the default pod network"
                          style={{ marginTop: '8px' }}
                        >
                          All pods in the affected scope will use this network instead of the default cluster network.
                          Only use Primary if you understand the implications.
                        </Alert>
                      )}
                    </div>
                  )}

                  {/* Summary confirmation box */}
                  {selectedCombination && (
                    <div
                      data-testid="guided-summary"
                      style={{
                        padding: '16px',
                        border: '1px solid var(--pf-v5-global--BorderColor--100)',
                        borderRadius: '8px',
                        backgroundColor: 'var(--pf-v5-global--BackgroundColor--200)',
                        marginBottom: '24px',
                      }}
                    >
                      <div style={{ display: 'flex', alignItems: 'center', gap: '8px', marginBottom: '8px' }}>
                        <Title headingLevel="h4">{selectedCombination.label}</Title>
                        <TierBadge tier={selectedCombination.tier} />
                      </div>
                      <Text component={TextVariants.small} style={{ marginBottom: '8px' }}>
                        {selectedCombination.description}
                      </Text>
                      <div style={{ display: 'flex', gap: '8px', flexWrap: 'wrap', marginBottom: '8px' }}>
                        <Label isCompact color="blue">{selectedCombination.topology}</Label>
                        <Label isCompact>{ipModeLabels[selectedCombination.ip_mode] || selectedCombination.ip_mode}</Label>
                        {selectedCombination.requires_vpc && <Label isCompact color="purple">VPC</Label>}
                      </div>
                      <IPModeInfoAlert
                        mode={selectedCombination.ip_mode}
                        description={selectedCombination.ip_mode_description}
                      />
                    </div>
                  )}

                  {/* Card grid */}
                  <Divider style={{ marginBottom: '16px' }} />
                  <ExpandableSection
                    toggleText={advancedExpanded ? 'Hide all network types' : 'Show all network types'}
                    isExpanded={advancedExpanded}
                    onToggle={(_e, expanded) => setAdvancedExpanded(expanded)}
                    data-testid="advanced-section"
                  >
                    {(['recommended', 'advanced', 'expert'] as NetworkTier[]).map((tier) => {
                      const items = grouped[tier];
                      if (!items || items.length === 0) return null;
                      return (
                        <div key={tier} style={{ marginBottom: '24px' }}>
                          <Title headingLevel="h4" style={{ marginBottom: '8px' }}>
                            {tierLabels[tier]}
                          </Title>
                          <Gallery hasGutter minWidths={{ default: '280px' }}>
                            {items.map((combo) => {
                              const isSelected = selectedCombination?.id === combo.id;
                              return (
                                <GalleryItem key={combo.id}>
                                  <Card
                                    isSelectable
                                    isSelected={isSelected}
                                    onClick={() => handleCardSelect(combo)}
                                    data-testid={`card-${combo.id}`}
                                    style={{
                                      cursor: 'pointer',
                                      border: isSelected ? selectedBorder : undefined,
                                    }}
                                  >
                                    <CardTitle>
                                      <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                                        <span>{combo.label}</span>
                                        <TierBadge tier={combo.tier} />
                                      </div>
                                    </CardTitle>
                                    <CardBody>
                                      <Text component={TextVariants.small} style={{ marginBottom: '8px' }}>
                                        {combo.description}
                                      </Text>
                                      <div style={{ display: 'flex', gap: '8px', flexWrap: 'wrap' }}>
                                        <Label isCompact color="blue">{combo.topology}</Label>
                                        <Label isCompact>{ipModeLabels[combo.ip_mode] || combo.ip_mode}</Label>
                                        {combo.requires_vpc && <Label isCompact color="purple">VPC</Label>}
                                      </div>
                                    </CardBody>
                                  </Card>
                                </GalleryItem>
                              );
                            })}
                          </Gallery>
                        </div>
                      );
                    })}
                  </ExpandableSection>
                </>
              )}
            </div>
          </WizardStep>

          {/* Step 2: Name & Namespace */}
          <WizardStep name="Name & Namespace" id="name-namespace" footer={{ isNextDisabled: !isStep2Valid }}>
            <div style={{ padding: '16px' }}>
              {selectedCombination && (
                <Alert
                  variant="info"
                  isInline
                  isPlain
                  title={`${selectedCombination.label} — IP mode: ${ipModeLabels[selectedCombination.ip_mode] || selectedCombination.ip_mode}`}
                  style={{ marginBottom: '16px' }}
                />
              )}
              <Form>
                <FormGroup label="Network Name" isRequired fieldId="network-name">
                  <TextInput
                    id="network-name"
                    value={name}
                    onChange={(_e, val) => setName(val)}
                    placeholder="my-network"
                    isRequired
                    validated={name.length === 0 ? 'default' : isNameValid ? 'success' : 'error'}
                  />
                  <FormHelperText>
                    <HelperText>
                      <HelperTextItem variant={name.length > 0 && !isNameValid ? 'error' : 'default'}>
                        Must be lowercase alphanumeric with optional hyphens.
                      </HelperTextItem>
                    </HelperText>
                  </FormHelperText>
                </FormGroup>

                {selectedCombination?.scope === 'UserDefinedNetwork' && (
                  <>
                    {selectedCombination.role === 'Primary' && !createNewNs && (
                      <Alert variant="info" isInline title="Primary UDN requires namespace label" style={{ marginBottom: '16px' }}>
                        Only namespaces created with the <code>k8s.ovn.org/primary-user-defined-network</code> label are shown. This label is immutable after creation.
                      </Alert>
                    )}
                    {!createNewNs ? (
                      <FormGroup label="Namespace" isRequired fieldId="namespace">
                        <FormSelect
                          id="namespace"
                          value={namespace}
                          onChange={(_e, val) => {
                            if (val === '__create_new__') {
                              setCreateNewNs(true);
                              setNamespace('');
                            } else {
                              setNamespace(val);
                            }
                          }}
                        >
                          <FormSelectOption value="" label="Select a namespace" isPlaceholder />
                          {selectedCombination.role === 'Primary' && (
                            <FormSelectOption value="__create_new__" label="+ Create new namespace (with primary label)" />
                          )}
                          {allNamespaceInfos
                            .filter((ns) => selectedCombination.role !== 'Primary' || ns.hasPrimaryLabel)
                            .map((ns) => (
                              <FormSelectOption key={ns.name} value={ns.name} label={ns.name} />
                            ))}
                        </FormSelect>
                        {selectedCombination.role === 'Primary' && allNamespaceInfos.filter((ns) => ns.hasPrimaryLabel).length === 0 && (
                          <FormHelperText>
                            <HelperText>
                              <HelperTextItem variant="warning">
                                No namespaces with the primary label exist. Create a new one below.
                              </HelperTextItem>
                            </HelperText>
                          </FormHelperText>
                        )}
                      </FormGroup>
                    ) : (
                      <FormGroup label="New Namespace Name" isRequired fieldId="new-namespace">
                        <TextInput
                          id="new-namespace"
                          value={newNamespaceName}
                          onChange={(_e, val) => setNewNamespaceName(val)}
                          placeholder="my-namespace"
                          isRequired
                          validated={newNamespaceName.length === 0 ? 'default' : isNewNsNameValid ? 'success' : 'error'}
                        />
                        <FormHelperText>
                          <HelperText>
                            <HelperTextItem>
                              A new namespace will be created with the <code>k8s.ovn.org/primary-user-defined-network</code> label.
                            </HelperTextItem>
                          </HelperText>
                        </FormHelperText>
                        <Button variant="link" size="sm" onClick={() => { setCreateNewNs(false); setNewNamespaceName(''); }} style={{ marginTop: '4px' }}>
                          Select existing namespace instead
                        </Button>
                      </FormGroup>
                    )}
                  </>
                )}

                {selectedCombination?.scope === 'ClusterUserDefinedNetwork' && (
                  <FormGroup
                    label="Target Namespaces"
                    fieldId="target-namespaces"
                  >
                    <FormHelperText>
                      <HelperText>
                        <HelperTextItem>
                          {targetNamespaces.length === 0
                            ? 'Select at least one namespace.'
                            : `NADs will be created in ${targetNamespaces.length} namespace(s).`}
                        </HelperTextItem>
                      </HelperText>
                    </FormHelperText>
                    {selectedCombination.role === 'Primary' && (
                      <Alert variant="warning" isInline isPlain title="Primary CUDN requires labeled namespaces" style={{ marginBottom: '8px', marginTop: '8px' }}>
                        Namespaces must have <code>k8s.ovn.org/primary-user-defined-network</code> label (set at creation time). Namespaces without the label are marked below.
                      </Alert>
                    )}
                    {selectedCombination.role === 'Primary' && (
                      <div style={{ marginBottom: '8px', marginTop: '8px' }}>
                        {!createNewNs ? (
                          <Button variant="link" size="sm" onClick={() => setCreateNewNs(true)}>
                            + Create new namespace with primary label
                          </Button>
                        ) : (
                          <div style={{ display: 'flex', gap: '8px', alignItems: 'flex-end' }}>
                            <TextInput
                              id="cudn-new-ns"
                              value={newNamespaceName}
                              onChange={(_e, val) => setNewNamespaceName(val)}
                              placeholder="new-namespace-name"
                              style={{ maxWidth: '300px' }}
                            />
                            <Button
                              variant="secondary"
                              size="sm"
                              isDisabled={!newNamespaceName || !/^[a-z0-9]([a-z0-9-]*[a-z0-9])?$/.test(newNamespaceName)}
                              onClick={() => {
                                // Will be created on submit; add to targets for now
                                if (newNamespaceName && !targetNamespaces.includes(newNamespaceName)) {
                                  setTargetNamespaces((prev) => [...prev, newNamespaceName]);
                                }
                                setNewNamespaceName('');
                                setCreateNewNs(false);
                              }}
                            >
                              Add
                            </Button>
                            <Button variant="link" size="sm" onClick={() => { setCreateNewNs(false); setNewNamespaceName(''); }}>
                              Cancel
                            </Button>
                          </div>
                        )}
                      </div>
                    )}
                    <TextInputGroup style={{ marginBottom: '8px', marginTop: '8px' }}>
                      <TextInputGroupMain
                        placeholder="Filter namespaces..."
                        value={nsFilter}
                        onChange={(_e, val) => setNsFilter(val)}
                      />
                    </TextInputGroup>
                    <div style={{ maxHeight: '200px', overflow: 'auto', border: '1px solid var(--pf-v5-global--BorderColor--100)', borderRadius: '4px', padding: '8px' }}>
                      {allNamespaceInfos
                        .filter((ns) => !nsFilter || ns.name.includes(nsFilter))
                        .map((ns) => {
                          const isPrimary = selectedCombination.role === 'Primary';
                          const labelSuffix = isPrimary
                            ? ns.hasPrimaryLabel ? ' \u2713' : ' \u26a0 no primary label'
                            : '';
                          return (
                            <Checkbox
                              key={ns.name}
                              id={`ns-${ns.name}`}
                              label={`${ns.name}${labelSuffix}`}
                              isChecked={targetNamespaces.includes(ns.name)}
                              onChange={(_e, checked) => {
                                setTargetNamespaces((prev) =>
                                  checked ? [...prev, ns.name] : prev.filter((n) => n !== ns.name),
                                );
                              }}
                            />
                          );
                        })}
                      {/* Show namespaces that were added via "Create new" but don't exist yet */}
                      {targetNamespaces
                        .filter((ns) => !allNamespaces.includes(ns))
                        .map((ns) => (
                          <Checkbox
                            key={ns}
                            id={`ns-${ns}`}
                            label={`${ns} (new — will be created)`}
                            isChecked
                            onChange={(_e, checked) => {
                              if (!checked) {
                                setTargetNamespaces((prev) => prev.filter((n) => n !== ns));
                              }
                            }}
                          />
                        ))}
                    </div>
                    {selectedCombination.role === 'Primary' && targetNamespaces.length > 0 && (() => {
                      const unlabeled = targetNamespaces.filter((ns) => {
                        const info = allNamespaceInfos.find((n) => n.name === ns);
                        // New namespaces (not in allNamespaceInfos) will be created with label
                        return info && !info.hasPrimaryLabel;
                      });
                      if (unlabeled.length === 0) return null;
                      return (
                        <Alert variant="warning" isInline title="Namespace label warning" style={{ marginTop: '8px' }}>
                          These namespaces were not created with Primary network support and NADs will not be generated for them: <strong>{unlabeled.join(', ')}</strong>
                        </Alert>
                      );
                    })()}
                  </FormGroup>
                )}

                {/* CIDR for Layer2 Primary (non-VPC networks where subnets are required in the CRD) */}
                {needsCidrInStep2 && (
                  <FormGroup label="Subnet CIDR" isRequired fieldId="layer2-cidr-input">
                    <TextInput
                      id="layer2-cidr-input"
                      value={cidr}
                      onChange={(_e, val) => setCidr(val)}
                      placeholder="10.222.0.0/24"
                      isRequired
                    />
                    <FormHelperText>
                      <HelperText>
                        <HelperTextItem>
                          OVN will assign IPs from this subnet with persistent IPAM so VM addresses survive restarts.
                        </HelperTextItem>
                      </HelperText>
                    </FormHelperText>
                  </FormGroup>
                )}

                {selectedCombination && (
                  <div style={{ marginTop: '16px' }}>
                    <IPModeInfoAlert
                      mode={selectedCombination.ip_mode}
                      description={selectedCombination.ip_mode_description}
                    />
                  </div>
                )}
              </Form>
            </div>
          </WizardStep>

          {/* Step 3: VPC Configuration (conditional) */}
          <WizardStep
            name="VPC Configuration"
            id="vpc-config"
            isHidden={!selectedCombination?.requires_vpc}
            footer={{ isNextDisabled: !isStep3Valid }}
          >
            <div style={{ padding: '16px' }}>
              <Form>
                <FormGroup label="VPC" isRequired fieldId="vpc-select">
                  <FormSelect
                    id="vpc-select"
                    value={vpcId}
                    onChange={(_e, val) => setVpcId(val)}
                  >
                    <FormSelectOption value="" label="Select a VPC" isPlaceholder />
                    {(vpcs || []).map((v) => (
                      <FormSelectOption key={v.id} value={v.id} label={v.name || v.id} />
                    ))}
                  </FormSelect>
                </FormGroup>

                <FormGroup label="Zone" isRequired fieldId="zone-select">
                  <FormSelect
                    id="zone-select"
                    value={zone}
                    onChange={(_e, val) => setZone(val)}
                  >
                    <FormSelectOption value="" label="Select a zone" isPlaceholder />
                    {(zones || []).map((z) => (
                      <FormSelectOption key={z.name} value={z.name} label={z.name || ''} />
                    ))}
                  </FormSelect>
                </FormGroup>

                <FormGroup label="Subnet Source" fieldId="subnet-source">
                  <ToggleGroup aria-label="Subnet source">
                    <ToggleGroupItem
                      text="Create new subnet"
                      isSelected={subnetSource === 'create'}
                      onChange={() => setSubnetSource('create')}
                    />
                    <ToggleGroupItem
                      text="Use existing subnet"
                      isSelected={subnetSource === 'existing'}
                      onChange={() => setSubnetSource('existing')}
                    />
                  </ToggleGroup>
                </FormGroup>

                {subnetSource === 'create' && (
                  <FormGroup label="CIDR Block" isRequired fieldId="cidr-input">
                    <TextInput
                      id="cidr-input"
                      value={cidr}
                      onChange={(_e, val) => { setCidr(val); setCreatePrefix(false); }}
                      placeholder="10.240.0.0/24"
                      isRequired
                      validated={cidrOutsidePrefix && !createPrefix ? 'error' : 'default'}
                    />
                    {vpcId && (
                      <FormHelperText>
                        <HelperText>
                          {cidrOutsidePrefix && !createPrefix ? (
                            <HelperTextItem variant="error">
                              CIDR does not fit within any VPC address prefix. Choose a CIDR within one of the listed ranges, or check the box below to create a new prefix.
                            </HelperTextItem>
                          ) : (
                            <HelperTextItem>
                              {prefixesLoading ? (
                                'Loading address prefixes...'
                              ) : !addressPrefixes?.length ? (
                                'No address prefixes found for this VPC.'
                              ) : (
                                <>
                                  CIDR must fit within a VPC address prefix:{' '}
                                  {addressPrefixes.map((p, i) => (
                                    <span key={p.cidr}>
                                      {i > 0 && ', '}
                                      <code>{p.cidr}</code>
                                      <small> ({p.zone})</small>
                                    </span>
                                  ))}
                                </>
                              )}
                            </HelperTextItem>
                          )}
                        </HelperText>
                      </FormHelperText>
                    )}
                    {cidrOutsidePrefix && (
                      <div style={{ marginTop: '8px' }}>
                        <Checkbox
                          id="create-prefix-checkbox"
                          label="Create a VPC address prefix for this CIDR"
                          isChecked={createPrefix}
                          onChange={(_e, checked) => setCreatePrefix(checked)}
                        />
                        {createPrefix && zone && (
                          <Alert variant="info" isInline isPlain title="" style={{ marginTop: '8px' }}>
                            A new VPC address prefix <code>{cidr}</code> will be created in zone <strong>{zone}</strong> before the network is created.
                          </Alert>
                        )}
                        {createPrefix && !zone && (
                          <FormHelperText>
                            <HelperText>
                              <HelperTextItem variant="warning">
                                Select a zone above before creating the prefix.
                              </HelperTextItem>
                            </HelperText>
                          </FormHelperText>
                        )}
                      </div>
                    )}
                    {overlappingSubnet && (
                      <Alert variant="warning" isInline title="CIDR overlaps an existing subnet" style={{ marginTop: '8px' }}>
                        Overlaps subnet "{overlappingSubnet.name}" ({overlappingSubnet.ipv4CidrBlock}). To reuse it, choose &quot;Use existing subnet&quot; instead.
                      </Alert>
                    )}
                  </FormGroup>
                )}

                {subnetSource === 'existing' && (
                  <>
                    <FormGroup label="Existing Subnet" isRequired fieldId="existing-subnet-select">
                      <FormSelect
                        id="existing-subnet-select"
                        value={existingSubnetId}
                        onChange={(_e, val) => setExistingSubnetId(val)}
                      >
                        <FormSelectOption value="" label={subnetsLoading ? 'Loading subnets...' : 'Select a subnet'} isPlaceholder />
                        {(availableSubnets || []).map((s) => (
                          <FormSelectOption
                            key={s.id}
                            value={s.id}
                            label={`${s.name || s.id} — ${s.ipv4CidrBlock} (${s.zone?.name || s.zone?.id})`}
                          />
                        ))}
                      </FormSelect>
                      <FormHelperText>
                        <HelperText>
                          <HelperTextItem>
                            Select an existing VPC subnet to attach to this LocalNet network.
                          </HelperTextItem>
                        </HelperText>
                      </FormHelperText>
                    </FormGroup>
                    <FormGroup label="Or enter subnet ID manually" fieldId="existing-subnet-id-input">
                      <TextInput
                        id="existing-subnet-id-input"
                        value={existingSubnetId}
                        onChange={(_e, val) => setExistingSubnetId(val)}
                        placeholder="0717-xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx"
                      />
                    </FormGroup>
                  </>
                )}

                <FormGroup label="VLAN ID" isRequired fieldId="vlan-id-input">
                  <TextInput
                    id="vlan-id-input"
                    value={vlanId}
                    onChange={(_e, val) => setVlanId(val)}
                    placeholder={`e.g. ${suggestedVlanId}`}
                    isRequired
                    validated={vlanId.length === 0 ? 'default' : vlanOk ? 'success' : 'error'}
                  />
                  <FormHelperText>
                    <HelperText>
                      {vlanId.length > 0 && !vlanIdValid ? (
                        <HelperTextItem variant="error">
                          VLAN ID must be a number between 1 and 4094.
                        </HelperTextItem>
                      ) : vlanIdInUse ? (
                        <HelperTextItem variant="error">
                          VLAN ID {parsedVlanId} is already in use by another network.
                        </HelperTextItem>
                      ) : (
                        <HelperTextItem>
                          Valid range: 1–4094.
                          {usedVlanIds.size > 0 && ` In use: ${[...usedVlanIds].sort((a, b) => a - b).join(', ')}.`}
                          {vlanId.length === 0 && ` Suggested: ${suggestedVlanId}.`}
                        </HelperTextItem>
                      )}
                    </HelperText>
                  </FormHelperText>
                </FormGroup>

                {subnetSource === 'create' && (
                  <>
                    <FormGroup label="Security Groups" fieldId="sg-select">
                      <FormSelect
                        id="sg-select"
                        value={securityGroupIds[0] || ''}
                        onChange={(_e, val) => setSecurityGroupIds(val ? [val] : [])}
                      >
                        <FormSelectOption value="" label="None (optional)" isPlaceholder />
                        {(securityGroups || []).map((sg) => (
                          <FormSelectOption key={sg.id} value={sg.id} label={sg.name || sg.id} />
                        ))}
                      </FormSelect>
                    </FormGroup>

                    <FormGroup label="Network ACL" fieldId="acl-select">
                      <FormSelect
                        id="acl-select"
                        value={aclId}
                        onChange={(_e, val) => setAclId(val)}
                      >
                        <FormSelectOption value="" label="None (optional)" isPlaceholder />
                        {(networkAcls || []).map((acl) => (
                          <FormSelectOption key={acl.id} value={acl.id} label={acl.name || acl.id} />
                        ))}
                      </FormSelect>
                    </FormGroup>

                    <FormGroup label="Public Gateway" fieldId="pgw-select">
                      <FormSelect
                        id="pgw-select"
                        value={publicGatewayId}
                        onChange={(_e, val) => setPublicGatewayId(val)}
                      >
                        <FormSelectOption value="" label="None (private only)" isPlaceholder />
                        {(publicGateways || []).map((pgw) => (
                          <FormSelectOption key={pgw.id} value={pgw.id} label={`${pgw.name} (${pgw.zone?.name || pgw.zone})`} />
                        ))}
                      </FormSelect>
                      <FormHelperText>
                        <HelperText>
                          <HelperTextItem>Optional: provides outbound internet for VMs without per-VM floating IPs</HelperTextItem>
                        </HelperText>
                      </FormHelperText>
                    </FormGroup>
                  </>
                )}
              </Form>
            </div>
          </WizardStep>

          {/* Step: Gateway Configuration (Layer 2 path only) */}
          <WizardStep
            name="Gateway"
            id="gateway-config"
            isHidden={wizardPath !== 'layer2'}
            footer={{ isNextDisabled: !isGatewayStepValid }}
          >
            <div style={{ padding: '16px' }}>
              <Text component={TextVariants.p} style={{ marginBottom: '16px' }}>
                Optionally attach a network gateway for VPC connectivity or inter-network routing.
              </Text>

              <div style={{ display: 'flex', gap: '16px', marginBottom: '24px' }}>
                {(['none', 'new', 'existing'] as const).map((opt) => (
                  <Card
                    key={opt}
                    isSelectable
                    isSelected={gatewayOption === opt}
                    onClick={() => setGatewayOption(opt)}
                    style={{
                      flex: 1,
                      cursor: 'pointer',
                      border: gatewayOption === opt ? selectedBorder : undefined,
                    }}
                  >
                    <CardTitle>
                      {opt === 'none' && 'No Gateway'}
                      {opt === 'new' && 'New Gateway'}
                      {opt === 'existing' && 'Existing Gateway'}
                    </CardTitle>
                    <CardBody>
                      <Text component={TextVariants.small}>
                        {opt === 'none' && 'Create the L2 network without a gateway. You can add one later.'}
                        {opt === 'new' && 'Create a new network gateway alongside this network.'}
                        {opt === 'existing' && 'Attach this network to an existing gateway.'}
                      </Text>
                    </CardBody>
                  </Card>
                ))}
              </div>

              {/* New Gateway form */}
              {gatewayOption === 'new' && (
                <Form>
                  <FormGroup label="Gateway Name" isRequired fieldId="gw-name">
                    <TextInput
                      id="gw-name"
                      value={gatewayName}
                      onChange={(_e, val) => setGatewayName(val)}
                      placeholder="my-gateway"
                      isRequired
                      validated={gatewayName.length === 0 ? 'default' : isGatewayNameValid ? 'success' : 'error'}
                    />
                  </FormGroup>

                  <FormGroup label="Gateway Namespace" isRequired fieldId="gw-namespace">
                    <FormSelect
                      id="gw-namespace"
                      value={gatewayNamespace}
                      onChange={(_e, val) => setGatewayNamespace(val)}
                    >
                      {allNamespaceInfos.map((ns) => (
                        <FormSelectOption key={ns.name} value={ns.name} label={ns.name} />
                      ))}
                    </FormSelect>
                  </FormGroup>

                  <FormGroup label="Mode" fieldId="gw-mode">
                    <ToggleGroup aria-label="Gateway mode">
                      <ToggleGroupItem
                        text="Full Gateway"
                        isSelected={gatewayMode === 'Gateway'}
                        onChange={() => setGatewayMode('Gateway')}
                      />
                      <ToggleGroupItem
                        text="Internal Router"
                        isSelected={gatewayMode === 'Router'}
                        onChange={() => setGatewayMode('Router')}
                      />
                    </ToggleGroup>
                    <div style={{ marginTop: '8px' }}>
                      <Label isCompact color={gatewayMode === 'Gateway' ? 'green' : 'blue'}>
                        {gatewayMode === 'Gateway'
                          ? 'Full Gateway: includes VPC uplink with optional FIP/PAR'
                          : 'Internal Router: routes between internal networks only, no VPC uplink'}
                      </Label>
                    </div>
                  </FormGroup>

                  {/* Uplink config (Full Gateway mode only) */}
                  {gatewayMode === 'Gateway' && (
                    <>
                      <Divider style={{ margin: '16px 0' }} />
                      <Title headingLevel="h4" style={{ marginBottom: '8px' }}>Uplink Configuration</Title>

                      <FormGroup label="Uplink Network" isRequired fieldId="gw-uplink">
                        <FormSelect
                          id="gw-uplink"
                          value={gatewayUplinkIsNew ? '__create_new__' : gatewayUplinkNetwork}
                          onChange={(_e, val) => {
                            if (val === '__create_new__') {
                              setGatewayUplinkIsNew(true);
                              setGatewayUplinkNetwork('');
                            } else {
                              setGatewayUplinkIsNew(false);
                              setGatewayUplinkNetwork(val);
                            }
                          }}
                        >
                          <FormSelectOption value="" label="Select a LocalNet network" isPlaceholder />
                          <FormSelectOption value="__create_new__" label="+ Create new LocalNet" />
                          {localNetNetworks.map((n) => (
                            <FormSelectOption key={n.name} value={n.name} label={n.name} />
                          ))}
                        </FormSelect>
                        <FormHelperText>
                          <HelperText>
                            <HelperTextItem>
                              The uplink LocalNet provides VPC connectivity for the gateway.
                            </HelperTextItem>
                          </HelperText>
                        </FormHelperText>
                      </FormGroup>

                      {/* Inline VPC config for new uplink LocalNet */}
                      {gatewayUplinkIsNew && (
                        <div style={{ marginLeft: '16px', paddingLeft: '16px', borderLeft: '2px solid var(--pf-v5-global--BorderColor--100)' }}>
                          <Title headingLevel="h5" style={{ marginBottom: '8px' }}>New Uplink LocalNet</Title>

                          <FormGroup label="Uplink Name" isRequired fieldId="uplink-name">
                            <TextInput
                              id="uplink-name"
                              value={uplinkName}
                              onChange={(_e, val) => setUplinkName(val)}
                              placeholder="my-uplink-localnet"
                              isRequired
                            />
                          </FormGroup>

                          <FormGroup label="VPC" isRequired fieldId="uplink-vpc">
                            <FormSelect
                              id="uplink-vpc"
                              value={uplinkVpcId}
                              onChange={(_e, val) => setUplinkVpcId(val)}
                            >
                              <FormSelectOption value="" label="Select a VPC" isPlaceholder />
                              {(vpcs || []).map((v) => (
                                <FormSelectOption key={v.id} value={v.id} label={v.name || v.id} />
                              ))}
                            </FormSelect>
                          </FormGroup>

                          <FormGroup label="Zone" isRequired fieldId="uplink-zone">
                            <FormSelect
                              id="uplink-zone"
                              value={uplinkZone}
                              onChange={(_e, val) => setUplinkZone(val)}
                            >
                              <FormSelectOption value="" label="Select a zone" isPlaceholder />
                              {(zones || []).map((z) => (
                                <FormSelectOption key={z.name} value={z.name} label={z.name || ''} />
                              ))}
                            </FormSelect>
                          </FormGroup>

                          <FormGroup label="CIDR Block" isRequired fieldId="uplink-cidr">
                            <TextInput
                              id="uplink-cidr"
                              value={uplinkCidr}
                              onChange={(_e, val) => setUplinkCidr(val)}
                              placeholder="10.240.0.0/24"
                              isRequired
                            />
                          </FormGroup>

                          <FormGroup label="VLAN ID" isRequired fieldId="uplink-vlan">
                            <TextInput
                              id="uplink-vlan"
                              value={uplinkVlanId}
                              onChange={(_e, val) => setUplinkVlanId(val)}
                              placeholder="e.g. 200"
                              isRequired
                              validated={uplinkVlanId.length === 0 ? 'default' : uplinkVlanOk ? 'success' : 'error'}
                            />
                            <FormHelperText>
                              <HelperText>
                                {uplinkVlanId.length > 0 && !uplinkVlanIdValid ? (
                                  <HelperTextItem variant="error">
                                    VLAN ID must be a number between 1 and 4094.
                                  </HelperTextItem>
                                ) : uplinkVlanIdInUse ? (
                                  <HelperTextItem variant="error">
                                    VLAN ID {parsedUplinkVlanId} is already in use by another network.
                                  </HelperTextItem>
                                ) : (
                                  <HelperTextItem>
                                    Valid range: 1–4094.
                                  </HelperTextItem>
                                )}
                              </HelperText>
                            </FormHelperText>
                          </FormGroup>

                          <FormGroup label="Security Groups" fieldId="uplink-sg">
                            <FormSelect
                              id="uplink-sg"
                              value={uplinkSecurityGroupIds[0] || ''}
                              onChange={(_e, val) => setUplinkSecurityGroupIds(val ? [val] : [])}
                            >
                              <FormSelectOption value="" label="None (optional)" isPlaceholder />
                              {(securityGroups || []).map((sg) => (
                                <FormSelectOption key={sg.id} value={sg.id} label={sg.name || sg.id} />
                              ))}
                            </FormSelect>
                          </FormGroup>

                          <FormGroup label="Network ACL" fieldId="uplink-acl">
                            <FormSelect
                              id="uplink-acl"
                              value={uplinkAclId}
                              onChange={(_e, val) => setUplinkAclId(val)}
                            >
                              <FormSelectOption value="" label="None (optional)" isPlaceholder />
                              {(networkAcls || []).map((acl) => (
                                <FormSelectOption key={acl.id} value={acl.id} label={acl.name || acl.id} />
                              ))}
                            </FormSelect>
                          </FormGroup>
                        </div>
                      )}

                      <FormGroup label="Floating IP" fieldId="gw-fip">
                        <Switch
                          id="gw-fip"
                          label="Enabled"
                          labelOff="Disabled"
                          isChecked={gatewayFipEnabled}
                          onChange={(_e, checked) => setGatewayFipEnabled(checked)}
                        />
                      </FormGroup>

                      <FormGroup label="Public Address Range (PAR)" fieldId="gw-par">
                        <Switch
                          id="gw-par"
                          label="Enabled"
                          labelOff="Disabled"
                          isChecked={gatewayParEnabled}
                          onChange={(_e, checked) => setGatewayParEnabled(checked)}
                        />
                        {gatewayParEnabled && (
                          <div style={{ marginTop: '8px' }}>
                            <FormGroup label="Prefix Length" fieldId="gw-par-prefix">
                              <FormSelect
                                id="gw-par-prefix"
                                value={String(gatewayParPrefixLength)}
                                onChange={(_e, val) => setGatewayParPrefixLength(parseInt(val, 10))}
                              >
                                {[28, 29, 30, 31, 32].map((pl) => (
                                  <FormSelectOption key={pl} value={String(pl)} label={`/${pl}`} />
                                ))}
                              </FormSelect>
                            </FormGroup>
                          </div>
                        )}
                      </FormGroup>
                    </>
                  )}

                  <Divider style={{ margin: '16px 0' }} />

                  <FormGroup label="Router Address on L2 Network" isRequired fieldId="gw-router-addr">
                    <TextInput
                      id="gw-router-addr"
                      value={gatewayRouterAddress}
                      onChange={(_e, val) => setGatewayRouterAddress(val)}
                      placeholder="10.222.0.1/24"
                      isRequired
                      validated={gatewayRouterAddress.length === 0 ? 'default' : isValidCidr(gatewayRouterAddress) ? 'success' : 'error'}
                    />
                    <FormHelperText>
                      <HelperText>
                        <HelperTextItem variant={gatewayRouterAddress.length > 0 && !isValidCidr(gatewayRouterAddress) ? 'error' : 'default'}>
                          {gatewayRouterAddress.length > 0 && !isValidCidr(gatewayRouterAddress)
                            ? "Enter the router's address in CIDR notation, e.g. 10.240.64.1/24."
                            : 'IP address the gateway router will use on this L2 network (CIDR notation).'}
                        </HelperTextItem>
                      </HelperText>
                    </FormHelperText>
                  </FormGroup>

                  <FormGroup label="DHCP" fieldId="gw-dhcp">
                    <Switch
                      id="gw-dhcp"
                      label="Enabled"
                      labelOff="Disabled"
                      isChecked={gatewayDhcpEnabled}
                      onChange={(_e, checked) => setGatewayDhcpEnabled(checked)}
                    />
                    <FormHelperText>
                      <HelperText>
                        <HelperTextItem>
                          The gateway router pod runs its own DHCP server (dnsmasq) to assign IP addresses to VMs on this L2 network. This is separate from OVN-Kubernetes IPAM.
                        </HelperTextItem>
                      </HelperText>
                    </FormHelperText>
                  </FormGroup>
                </Form>
              )}

              {/* Existing Gateway form */}
              {gatewayOption === 'existing' && (
                <Form>
                  <FormGroup label="Select Gateway" isRequired fieldId="existing-gw">
                    <FormSelect
                      id="existing-gw"
                      value={existingGatewayName ? `${existingGatewayNamespace}/${existingGatewayName}` : ''}
                      onChange={(_e, val) => {
                        if (val) {
                          const [ns, n] = val.split('/');
                          setExistingGatewayNamespace(ns);
                          setExistingGatewayName(n);
                        } else {
                          setExistingGatewayNamespace('');
                          setExistingGatewayName('');
                        }
                      }}
                    >
                      <FormSelectOption value="" label="Select a gateway" isPlaceholder />
                      {(existingGateways || []).map((gw) => (
                        <FormSelectOption
                          key={`${gw.namespace}/${gw.name}`}
                          value={`${gw.namespace}/${gw.name}`}
                          label={`${gw.name} (${gw.namespace}) — ${gw.mode}`}
                        />
                      ))}
                    </FormSelect>
                  </FormGroup>

                  <FormGroup label="Router Address" isRequired fieldId="existing-gw-addr">
                    <TextInput
                      id="existing-gw-addr"
                      value={gatewayRouterAddress}
                      onChange={(_e, val) => setGatewayRouterAddress(val)}
                      placeholder="10.222.0.1/24"
                      isRequired
                      validated={gatewayRouterAddress.length === 0 ? 'default' : isValidCidr(gatewayRouterAddress) ? 'success' : 'error'}
                    />
                    <FormHelperText>
                      <HelperText>
                        <HelperTextItem variant={gatewayRouterAddress.length > 0 && !isValidCidr(gatewayRouterAddress) ? 'error' : 'default'}>
                          {gatewayRouterAddress.length > 0 && !isValidCidr(gatewayRouterAddress)
                            ? "Enter the router's address in CIDR notation, e.g. 10.240.64.1/24."
                            : 'IP address the gateway router will use on this new L2 network (CIDR notation).'}
                        </HelperTextItem>
                      </HelperText>
                    </FormHelperText>
                  </FormGroup>
                </Form>
              )}
            </div>
          </WizardStep>

          {/* Step 4: Review & Create */}
          <WizardStep
            name="Review"
            id="review"
            footer={{
              nextButtonText: 'Create',
              onNext: handleCreate,
              isNextDisabled: isCreating,
            }}
          >
            <div style={{ padding: '16px' }}>
              {createError && (
                <Alert variant="danger" isInline title="Creation failed" style={{ marginBottom: '16px' }}>
                  {createError}
                </Alert>
              )}

              {isCreating ? (
                <div style={{ textAlign: 'center', padding: '32px' }}>
                  <Spinner size="lg" />
                  <Text component={TextVariants.p} style={{ marginTop: '8px' }}>Creating network...</Text>
                </div>
              ) : (
                <>
                  <DescriptionList isHorizontal>
                    <DescriptionListGroup>
                      <DescriptionListTerm>Network Type</DescriptionListTerm>
                      <DescriptionListDescription>
                        {selectedCombination?.label}
                        {selectedCombination && (
                          <span style={{ marginLeft: '8px' }}>
                            <TierBadge tier={selectedCombination.tier} />
                          </span>
                        )}
                      </DescriptionListDescription>
                    </DescriptionListGroup>
                    <DescriptionListGroup>
                      <DescriptionListTerm>Topology</DescriptionListTerm>
                      <DescriptionListDescription>{selectedCombination?.topology}</DescriptionListDescription>
                    </DescriptionListGroup>
                    <DescriptionListGroup>
                      <DescriptionListTerm>Scope</DescriptionListTerm>
                      <DescriptionListDescription>
                        {selectedCombination?.scope === 'ClusterUserDefinedNetwork' ? 'Cluster-wide' : 'Namespace-scoped'}
                      </DescriptionListDescription>
                    </DescriptionListGroup>
                    <DescriptionListGroup>
                      <DescriptionListTerm>Role</DescriptionListTerm>
                      <DescriptionListDescription>{selectedCombination?.role}</DescriptionListDescription>
                    </DescriptionListGroup>
                    <DescriptionListGroup>
                      <DescriptionListTerm>Name</DescriptionListTerm>
                      <DescriptionListDescription>{name}</DescriptionListDescription>
                    </DescriptionListGroup>
                    {selectedCombination?.scope === 'UserDefinedNetwork' && (
                      <DescriptionListGroup>
                        <DescriptionListTerm>Namespace</DescriptionListTerm>
                        <DescriptionListDescription>
                          {createNewNs ? `${newNamespaceName} (new)` : namespace}
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                    )}
                    {selectedCombination?.scope === 'ClusterUserDefinedNetwork' && (
                      <DescriptionListGroup>
                        <DescriptionListTerm>Target Namespaces</DescriptionListTerm>
                        <DescriptionListDescription>
                          {targetNamespaces.join(', ')}
                        </DescriptionListDescription>
                      </DescriptionListGroup>
                    )}
                    {cidr && !selectedCombination?.requires_vpc && (
                      <DescriptionListGroup>
                        <DescriptionListTerm>Subnet CIDR</DescriptionListTerm>
                        <DescriptionListDescription>{cidr}</DescriptionListDescription>
                      </DescriptionListGroup>
                    )}
                  </DescriptionList>

                  {selectedCombination?.requires_vpc && (
                    <>
                      <Divider style={{ marginTop: '16px', marginBottom: '16px' }} />
                      <Title headingLevel="h4" style={{ marginBottom: '8px' }}>VPC Configuration</Title>
                      <DescriptionList isHorizontal>
                        <DescriptionListGroup>
                          <DescriptionListTerm>VPC</DescriptionListTerm>
                          <DescriptionListDescription>
                            {vpcs?.find((v) => v.id === vpcId)?.name || vpcId}
                          </DescriptionListDescription>
                        </DescriptionListGroup>
                        <DescriptionListGroup>
                          <DescriptionListTerm>Zone</DescriptionListTerm>
                          <DescriptionListDescription>{zone}</DescriptionListDescription>
                        </DescriptionListGroup>
                        {subnetSource === 'create' ? (
                          <DescriptionListGroup>
                            <DescriptionListTerm>CIDR</DescriptionListTerm>
                            <DescriptionListDescription>{cidr}</DescriptionListDescription>
                          </DescriptionListGroup>
                        ) : (
                          <DescriptionListGroup>
                            <DescriptionListTerm>Existing Subnet</DescriptionListTerm>
                            <DescriptionListDescription>
                              {availableSubnets?.find((s) => s.id === existingSubnetId)?.name || existingSubnetId}
                            </DescriptionListDescription>
                          </DescriptionListGroup>
                        )}
                        <DescriptionListGroup>
                          <DescriptionListTerm>VLAN ID</DescriptionListTerm>
                          <DescriptionListDescription>{vlanId}</DescriptionListDescription>
                        </DescriptionListGroup>
                        {securityGroupIds.length > 0 && (
                          <DescriptionListGroup>
                            <DescriptionListTerm>Security Groups</DescriptionListTerm>
                            <DescriptionListDescription>{securityGroupIds.join(', ')}</DescriptionListDescription>
                          </DescriptionListGroup>
                        )}
                        {aclId && (
                          <DescriptionListGroup>
                            <DescriptionListTerm>Network ACL</DescriptionListTerm>
                            <DescriptionListDescription>
                              {networkAcls?.find((a) => a.id === aclId)?.name || aclId}
                            </DescriptionListDescription>
                          </DescriptionListGroup>
                        )}
                        {publicGatewayId && (
                          <DescriptionListGroup>
                            <DescriptionListTerm>Public Gateway</DescriptionListTerm>
                            <DescriptionListDescription>
                              {publicGateways?.find((p) => p.id === publicGatewayId)?.name || publicGatewayId}
                            </DescriptionListDescription>
                          </DescriptionListGroup>
                        )}
                      </DescriptionList>
                    </>
                  )}

                  {/* Gateway configuration summary */}
                  {wizardPath === 'layer2' && gatewayOption !== 'none' && (
                    <>
                      <Divider style={{ marginTop: '16px', marginBottom: '16px' }} />
                      <Title headingLevel="h4" style={{ marginBottom: '8px' }}>Gateway Configuration</Title>
                      <DescriptionList isHorizontal>
                        {gatewayOption === 'new' && (
                          <>
                            <DescriptionListGroup>
                              <DescriptionListTerm>Gateway</DescriptionListTerm>
                              <DescriptionListDescription>{gatewayName} (new)</DescriptionListDescription>
                            </DescriptionListGroup>
                            <DescriptionListGroup>
                              <DescriptionListTerm>Gateway Namespace</DescriptionListTerm>
                              <DescriptionListDescription>{gatewayNamespace}</DescriptionListDescription>
                            </DescriptionListGroup>
                            <DescriptionListGroup>
                              <DescriptionListTerm>Mode</DescriptionListTerm>
                              <DescriptionListDescription>
                                {gatewayMode === 'Gateway' ? 'Full Gateway' : 'Internal Router'}
                              </DescriptionListDescription>
                            </DescriptionListGroup>
                            {gatewayMode === 'Gateway' && (
                              <DescriptionListGroup>
                                <DescriptionListTerm>Uplink Network</DescriptionListTerm>
                                <DescriptionListDescription>
                                  {gatewayUplinkIsNew ? `${uplinkName} (new LocalNet)` : gatewayUplinkNetwork}
                                </DescriptionListDescription>
                              </DescriptionListGroup>
                            )}
                            {gatewayMode === 'Gateway' && gatewayFipEnabled && (
                              <DescriptionListGroup>
                                <DescriptionListTerm>Floating IP</DescriptionListTerm>
                                <DescriptionListDescription>Enabled</DescriptionListDescription>
                              </DescriptionListGroup>
                            )}
                            {gatewayMode === 'Gateway' && gatewayParEnabled && (
                              <DescriptionListGroup>
                                <DescriptionListTerm>PAR</DescriptionListTerm>
                                <DescriptionListDescription>/{gatewayParPrefixLength}</DescriptionListDescription>
                              </DescriptionListGroup>
                            )}
                          </>
                        )}
                        {gatewayOption === 'existing' && (
                          <DescriptionListGroup>
                            <DescriptionListTerm>Gateway</DescriptionListTerm>
                            <DescriptionListDescription>
                              {existingGatewayName} ({existingGatewayNamespace}) — existing
                            </DescriptionListDescription>
                          </DescriptionListGroup>
                        )}
                        <DescriptionListGroup>
                          <DescriptionListTerm>Router Address</DescriptionListTerm>
                          <DescriptionListDescription>{gatewayRouterAddress}</DescriptionListDescription>
                        </DescriptionListGroup>
                        {gatewayOption === 'new' && (
                          <DescriptionListGroup>
                            <DescriptionListTerm>DHCP</DescriptionListTerm>
                            <DescriptionListDescription>{gatewayDhcpEnabled ? 'Enabled' : 'Disabled'}</DescriptionListDescription>
                          </DescriptionListGroup>
                        )}
                      </DescriptionList>
                    </>
                  )}

                  {selectedCombination && (
                    <div style={{ marginTop: '16px' }}>
                      <IPModeInfoAlert
                        mode={selectedCombination.ip_mode}
                        description={selectedCombination.ip_mode_description}
                      />
                    </div>
                  )}
                </>
              )}
            </div>
          </WizardStep>
        </Wizard>
      )}
    </Modal>
  );
};

NetworkCreationWizard.displayName = 'NetworkCreationWizard';
export default NetworkCreationWizard;
