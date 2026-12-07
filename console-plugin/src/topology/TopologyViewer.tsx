import React, { useState, useEffect, useCallback, useRef, useMemo } from 'react';
import ReactFlow, {
  Controls,
  Panel,
  Background,
  BackgroundVariant,
  Node,
  NodeMouseHandler,
  ReactFlowProvider,
  useReactFlow,
} from 'reactflow';
import 'reactflow/dist/style.css';
import './topology.css';
import {
  Toolbar,
  ToolbarContent,
  ToolbarItem,
  Button,
  ButtonVariant,
  Spinner,
  Alert,
  AlertVariant,
  Drawer,
  DrawerContent,
  Checkbox,
  Switch,
  SearchInput,
  EmptyState,
  EmptyStateHeader,
  EmptyStateBody,
} from '@patternfly/react-core';
import { CompressIcon, SyncAltIcon } from '@patternfly/react-icons';
import { useSearchParams } from 'react-router-dom-v5-compat';

import { MapVM, useTopologyMap } from '../api/topologyPath';
import { VMPathView } from './path/VMPathView';
import { nodeTypes, FILTER_NODE_TYPES, NODE_TYPE_LABELS, NODE_TYPES } from './nodes';
import { buildModel, matchSearch, modelHasId, resolveFocusTarget } from './model';
import { computeTieredLayout, computeTieredPathNodeIds, groupNodeId, isProblem, problemNodeIds, TopologyViewState } from './layout';
import { DetailPanel } from './components';
import {
  SelectedResource,
  TopologyNodeData,
  VMNodeData,
  NodeType,
  TIER,
  VMGroupData,
} from './types';
import { TOPOLOGY_STATE_HEX } from '../health/topologyHealth';

// The colour key. Blocked is red and Warning amber. Not checked is grey, never red.
const LEGEND: { state: 'ready' | 'attention' | 'warning' | 'na'; label: string }[] = [
  { state: 'ready', label: 'OK' },
  { state: 'attention', label: 'Blocked' },
  { state: 'warning', label: 'Warning' },
  { state: 'na', label: 'Not checked' },
];

const vmParam = (namespace: string, name: string) => `${namespace}/${name}`;

/** ?vm=<namespace>/<name>: both parts non-empty, nothing else. */
function parseVMRef(raw: string): { namespace: string; name: string } | null {
  const parts = raw.split('/');
  if (parts.length !== 2 || !parts[0] || !parts[1]) return null;
  return { namespace: parts[0], name: parts[1] };
}

const vmFields: ((vm: MapVM) => string[])[] = [
  (vm) => [vm.name],
  (vm) => [vmParam(vm.namespace, vm.name)],
  (vm) => vm.interfaces.map((i) => i.ip),
  (vm) => vm.interfaces.map((i) => i.mac),
];

/**
 * The VMs the query names. An exact match wins, checked in order on name,
 * ns/name, IP, then MAC (case-insensitive); the first field with any exact
 * match decides. Otherwise, the VMs whose fields contain the query.
 */
function matchingVMs(vms: MapVM[], query: string): MapVM[] {
  const q = query.trim().toLowerCase();
  if (!q) return [];
  for (const fields of vmFields) {
    const exact = vms.filter((vm) => fields(vm).some((f) => !!f && f.toLowerCase() === q));
    if (exact.length > 0) return exact;
  }
  return vms.filter((vm) => vmFields.some((fields) => fields(vm).some((f) => !!f && f.toLowerCase().includes(q))));
}

const TopologyViewerInner: React.FC = () => {
  const [refreshNonce, setRefreshNonce] = useState(0);
  const [searchParams, setSearchParams] = useSearchParams();
  const vmRef = searchParams.get('vm') ?? '';
  const vmTarget = useMemo(() => parseVMRef(vmRef), [vmRef]);
  const { data, loading: isLoading, error } = useTopologyMap(refreshNonce, vmTarget !== null);
  const model = useMemo(() => (data ? buildModel(data) : null), [data]);
  const [selectedResource, setSelectedResource] = useState<SelectedResource | null>(null);
  const [visibleTypes, setVisibleTypes] = useState<Set<NodeType>>(new Set(FILTER_NODE_TYPES));
  const [focusProblems, setFocusProblems] = useState(false);
  const [query, setQuery] = useState('');
  const [expandedGroups, setExpandedGroups] = useState<Set<string>>(new Set());
  const [groupPages, setGroupPages] = useState<Map<string, number>>(new Map());
  const reactFlow = useReactFlow();

  // Memoize nodeTypes to prevent re-renders
  const memoizedNodeTypes = useMemo(() => nodeTypes, []);

  // ── Group expand/collapse + paging ──
  const toggleGroup = useCallback((networkId: string) => {
    setExpandedGroups((prev) => {
      const next = new Set(prev);
      if (next.has(networkId)) next.delete(networkId);
      else next.add(networkId);
      return next;
    });
  }, []);

  const onGroupPage = useCallback((networkId: string, page: number) => {
    setGroupPages((prev) => new Map(prev).set(networkId, Math.max(0, page)));
  }, []);

  // ── Search / focus overrides ──
  const search = useMemo(() => (model ? matchSearch(model, query) : null), [model, query]);

  const focusOverrides = useMemo(() => {
    if (!focusProblems || !model) return null;
    const expand = new Set<string>();
    const pages = new Map<string, number>();
    for (const net of model.networks) {
      if (net.vms.length <= TIER.vmGroupThreshold) continue;
      const i = net.vms.findIndex((v) => isProblem(v.state));
      if (i >= 0) {
        expand.add(net.id);
        pages.set(net.id, Math.floor(i / TIER.vmPageSize));
      }
    }
    return { expand, pages };
  }, [focusProblems, model]);

  // ── Seed-don't-override precedence ──
  // search/focus used to be unioned into the view on every render, which made
  // them render-time overrides: they clobbered the pager mid-query and made
  // group-header clicks dead while a query or focus toggle was active, and
  // once cleared could leave stale state behind. Instead, a search or focus
  // change SEEDS the base expanded/page state once per INTENT change — a new
  // query legitimately repositions the page (page entries SET); focus only
  // fills in networks the user hasn't already paged. The effects are keyed on
  // the derived search/focusOverrides memos (keying on query alone would miss
  // a query typed before the model loaded), but those memos get a new identity
  // on every 30s model poll, so the lastSeededQuery/hasSeededFocus refs guard
  // against poll-driven re-seeding. After seeding, plain user interaction
  // (group toggle, pager) always wins — across polls too: no dead clicks,
  // collapsing a search-expanded group sticks, and clearing the query leaves
  // state as the user last left it.
  const lastSeededQuery = useRef<string | null>(null);
  useEffect(() => {
    if (!search) {
      lastSeededQuery.current = null;
      return;
    }
    if (lastSeededQuery.current === query) return;
    lastSeededQuery.current = query;
    setExpandedGroups((prev) => {
      let changed = false;
      const next = new Set(prev);
      for (const id of search.expandGroups) {
        if (!next.has(id)) { next.add(id); changed = true; }
      }
      return changed ? next : prev;
    });
    setGroupPages((prev) => {
      const next = new Map(prev);
      for (const [id, page] of search.groupPages) next.set(id, page);
      return next;
    });
    // query is read but deliberately not a dep: it only changes when search
    // does (search is derived from it), and the ref guard handles the rest.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [search]);

  const hasSeededFocus = useRef(false);
  useEffect(() => {
    if (!focusOverrides) {
      hasSeededFocus.current = false;
      return;
    }
    if (hasSeededFocus.current) return;
    hasSeededFocus.current = true;
    setExpandedGroups((prev) => {
      let changed = false;
      const next = new Set(prev);
      for (const id of focusOverrides.expand) {
        if (!next.has(id)) { next.add(id); changed = true; }
      }
      return changed ? next : prev;
    });
    setGroupPages((prev) => {
      let changed = false;
      const next = new Map(prev);
      for (const [id, page] of focusOverrides.pages) {
        if (!next.has(id)) { next.set(id, page); changed = true; }
      }
      return changed ? next : prev;
    });
  }, [focusOverrides]);

  const effectiveView: TopologyViewState = useMemo(
    () => ({ expandedGroups, groupPages }),
    [expandedGroups, groupPages],
  );

  // ── Derived layout ──
  const layout = useMemo(
    () =>
      model
        ? computeTieredLayout(model, effectiveView, { onGroupPage })
        : { nodes: [], edges: [] },
    [model, effectiveView, onGroupPage],
  );

  // ── Derived visibility + emphasis (selection > search > focus) ──
  const searchEmphasis = useMemo(() => {
    if (!search) return null;
    const s = new Set(search.matchedIds);
    for (const nid of search.expandGroups) {
      s.add(nid);
      s.add(groupNodeId(nid));
    }
    return s;
  }, [search]);

  // "Focus on problems" shows only blocked and warning nodes and their VMs.
  const focusIds = useMemo(() => (focusProblems && model ? problemNodeIds(model) : null), [focusProblems, model]);

  const displayNodes = useMemo(() => {
    return layout.nodes.map((n) => {
      const t = n.type as NodeType;
      const hidden =
        ((t === NODE_TYPES.VM || t === NODE_TYPES.VM_GROUP) && !visibleTypes.has(NODE_TYPES.VM)) ||
        (t === NODE_TYPES.FLOATING_IP && !visibleTypes.has(NODE_TYPES.FLOATING_IP)) ||
        (t === NODE_TYPES.PAR && !visibleTypes.has(NODE_TYPES.PAR)) ||
        (focusIds !== null && !focusIds.has(n.id));
      let opacity = 1;
      if (selectedResource) opacity = selectedResource.pathNodeIds.includes(n.id) ? 1 : 0.3;
      else if (searchEmphasis) opacity = searchEmphasis.has(n.id) ? 1 : 0.25;
      return { ...n, hidden, style: { ...n.style, opacity } };
    });
  }, [layout.nodes, visibleTypes, selectedResource, searchEmphasis, focusIds]);

  const displayEdges = useMemo(() => {
    const hiddenIds = new Set(displayNodes.filter((n) => n.hidden).map((n) => n.id));
    return layout.edges.map((e) => {
      let opacity = 1;
      if (selectedResource) {
        opacity =
          selectedResource.pathNodeIds.includes(e.source) &&
          selectedResource.pathNodeIds.includes(e.target)
            ? 1
            : 0.15;
      }
      return {
        ...e,
        hidden: hiddenIds.has(e.source) || hiddenIds.has(e.target),
        style: { ...e.style, opacity },
      };
    });
  }, [layout.edges, displayNodes, selectedResource]);

  // ── VM path view, carried in ?vm=<namespace>/<name> ──
  const openVMPath = useCallback(
    (namespace: string, name: string) => {
      setSearchParams((prev) => {
        const next = new URLSearchParams(prev);
        next.set('vm', vmParam(namespace, name));
        return next;
      });
    },
    [setSearchParams],
  );

  const closeVMPath = useCallback(() => {
    setSearchParams((prev) => {
      const next = new URLSearchParams(prev);
      next.delete('vm');
      return next;
    });
  }, [setSearchParams]);

  // ── Interaction ──
  const onNodeClick: NodeMouseHandler = useCallback(
    (_event, node: Node) => {
      if (!model) return;
      if (node.type === NODE_TYPES.VM_GROUP) {
        toggleGroup((node.data as VMGroupData).networkId);
        return;
      }
      if (node.type === NODE_TYPES.INTERNET) return;
      if (node.type === NODE_TYPES.VM) {
        const vm = node.data as VMNodeData;
        openVMPath(vm.namespace, vm.name);
        return;
      }
      setSelectedResource({
        id: node.id,
        type: node.type as NodeType,
        data: node.data as TopologyNodeData,
        pathNodeIds: computeTieredPathNodeIds(node.id, model),
      });
    },
    [model, toggleGroup, openVMPath],
  );

  const onPaneClick = useCallback(() => setSelectedResource(null), []);

  // ── Deep-link: ?focus=<name-or-id> preselects a node ──
  // Resolved against the MODEL (not the rendered layout) so a VM inside a
  // collapsed group can be found even though it has no node yet. If the
  // target is a VM in a group, seed expandedGroups/groupPages so the layout
  // renders it, then a second effect (on layout.nodes) selects it once it
  // actually appears and clears the pending target.
  const pendingFocusIdRef = useRef<string | null>(null);
  useEffect(() => {
    if (isLoading || !model) return;
    const focusValue = new URLSearchParams(window.location.search).get('focus');
    if (!focusValue) return;
    const target = resolveFocusTarget(model, focusValue);
    if (!target) return;
    if (target.networkId !== undefined && target.vmIndex !== undefined) {
      const owner = model.networks.find((n) => n.id === target.networkId);
      if (owner && owner.vms.length > TIER.vmGroupThreshold) {
        const page = Math.floor(target.vmIndex / TIER.vmPageSize);
        setExpandedGroups((prev) => new Set(prev).add(target.networkId!));
        setGroupPages((prev) => new Map(prev).set(target.networkId!, page));
      }
    }
    pendingFocusIdRef.current = target.id;
    // Run once after the first successful load — deliberately excludes
    // model from deps so it doesn't re-fire on every refresh.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [isLoading]);

  // Selects the pending focus target once its node is actually rendered
  // (e.g. after group expansion pushes it into layout.nodes), then clears it
  // so it doesn't re-fire on later polls/layouts.
  useEffect(() => {
    const pendingId = pendingFocusIdRef.current;
    if (!pendingId || !model) return;
    const target = layout.nodes.find((n) => n.id === pendingId);
    if (!target) return;
    onNodeClick({} as Parameters<NodeMouseHandler>[0], target);
    pendingFocusIdRef.current = null;
  }, [layout.nodes, model, onNodeClick]);

  // ── Selection must not go stale/ghost across the 30s poll ──
  // On every new model: if the selected resource no longer exists, clear the
  // selection (it would otherwise linger as a ghost pointing at nothing). If
  // it still exists, recompute pathNodeIds against the fresh model and, once
  // the node reappears in the fresh layout, refresh its `data` too so the
  // DetailPanel shows current values rather than a stale snapshot.
  useEffect(() => {
    if (!model || !selectedResource) return;
    if (!modelHasId(model, selectedResource.id)) {
      setSelectedResource(null);
      return;
    }
    const pathNodeIds = computeTieredPathNodeIds(selectedResource.id, model);
    const freshNode = layout.nodes.find((n) => n.id === selectedResource.id);
    const data = freshNode ? (freshNode.data as TopologyNodeData) : selectedResource.data;
    setSelectedResource((prev) => {
      if (!prev || prev.id !== selectedResource.id) return prev;
      return { ...prev, pathNodeIds, data };
    });
    // Keyed on model so this runs once per poll, not on every layout/selection render.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [model]);

  // ── Keyboard: Escape to clear ──
  useEffect(() => {
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onPaneClick();
    };
    window.addEventListener('keydown', handleKeyDown);
    return () => window.removeEventListener('keydown', handleKeyDown);
  }, [onPaneClick]);

  // Enter opens the path view when the query names exactly one VM (exact match first).
  const onSearchKeyDown = useCallback(
    (e: React.KeyboardEvent) => {
      if (e.key !== 'Enter') return;
      const matches = matchingVMs(data?.vms ?? [], query);
      if (matches.length === 1) openVMPath(matches[0].namespace, matches[0].name);
    },
    [data, query, openVMPath],
  );

  // ── Fit to screen ──
  const handleFitView = useCallback(() => {
    reactFlow.fitView({ padding: 0.1, duration: 300 });
  }, [reactFlow]);

  // ── Toggle filter ──
  const handleTypeToggle = useCallback(
    (nodeType: NodeType) => {
      setVisibleTypes((prev) => {
        const next = new Set(prev);
        if (next.has(nodeType)) {
          next.delete(nodeType);
        } else {
          next.add(nodeType);
        }
        return next;
      });
    },
    [],
  );

  const fetchedAt = data?.vpcFetchedAt ? new Date(data.vpcFetchedAt) : undefined;
  const vpcDataAge =
    fetchedAt && !isNaN(fetchedAt.getTime()) ? `VPC data as of ${fetchedAt.toLocaleTimeString('en-GB')}` : undefined;

  // ── Colour key, fixed in a corner of the map ──
  const colourKey = (
    <div
      data-testid="colour-key"
      style={{
        background: 'rgba(28, 28, 35, 0.92)',
        border: '1px solid #444',
        borderRadius: 4,
        padding: '6px 10px',
        fontSize: 11,
        color: '#e0e0e0',
        display: 'flex',
        flexDirection: 'column',
        gap: 3,
        maxWidth: 220,
      }}
    >
      {LEGEND.map(({ state, label }) => (
        <span key={state} style={{ display: 'flex', alignItems: 'center', gap: 6 }}>
          <span
            data-testid="colour-key-dot"
            style={{ display: 'inline-block', width: 10, height: 10, borderRadius: '50%', backgroundColor: TOPOLOGY_STATE_HEX[state] }}
          />
          <span>{label}</span>
        </span>
      ))}
      <span style={{ color: '#a0a0a0' }}>no dot — no path (for example, a stopped VM)</span>
      <span style={{ color: '#a0a0a0' }}>A VM&apos;s colour is its worst step in or out.</span>
    </div>
  );

  // ── Toolbar ──
  const toolbar = (
    <Toolbar>
      <ToolbarContent>
        <ToolbarItem>
          <Button
            icon={<CompressIcon />}
            variant={ButtonVariant.control}
            onClick={handleFitView}
            aria-label="Fit to screen"
          />
        </ToolbarItem>

        <ToolbarItem>
          <div onKeyDown={onSearchKeyDown}>
            <SearchInput
              placeholder="Search name, IP, MAC"
              value={query}
              onChange={(_event, value) => setQuery(value)}
              onClear={() => setQuery('')}
              style={{ width: 240 }}
            />
          </div>
        </ToolbarItem>

        <ToolbarItem>
          <div style={{ display: 'flex', gap: 8 }}>
            {FILTER_NODE_TYPES.map((nt) => (
              <Checkbox
                key={nt}
                id={`filter-${nt}`}
                label={NODE_TYPE_LABELS[nt]}
                isChecked={visibleTypes.has(nt)}
                onChange={() => handleTypeToggle(nt)}
              />
            ))}
          </div>
        </ToolbarItem>

        <ToolbarItem>
          <Button icon={<SyncAltIcon />} variant={ButtonVariant.secondary} onClick={() => setRefreshNonce((n) => n + 1)}>
            Refresh
          </Button>
        </ToolbarItem>

        <ToolbarItem>
          <Switch
            id="focus-on-problems"
            label="Focus on problems"
            isChecked={focusProblems}
            onChange={(_event, checked) => setFocusProblems(checked)}
          />
        </ToolbarItem>

        <ToolbarItem>
          <span style={{ fontSize: '0.875rem', color: 'var(--pf-v5-global--Color--200)' }}>
            {model ? `${model.counts.networks} networks | ${model.counts.vms} VMs | ${model.counts.gateways} gateways` : ''}
          </span>
        </ToolbarItem>

        {vpcDataAge && (
          <ToolbarItem>
            <span style={{ fontSize: '0.8rem', color: 'var(--pf-v5-global--Color--200)' }}>{vpcDataAge}</span>
          </ToolbarItem>
        )}
      </ToolbarContent>
    </Toolbar>
  );

  // ── VM path view replaces the map while ?vm= is set ──
  if (vmTarget) {
    return <VMPathView key={vmRef} namespace={vmTarget.namespace} name={vmTarget.name} onBack={closeVMPath} />;
  }

  // ── Loading / Error states ──
  if (isLoading) {
    return (
      <div style={{ textAlign: 'center', padding: 50 }}>
        <Spinner size="lg" />
      </div>
    );
  }

  if (error && !data) {
    return (
      <Alert variant={AlertVariant.danger} title="Error" isInline>
        {error}
      </Alert>
    );
  }

  // ── Detail panel ──
  const drawerPanel = selectedResource ? (
    <DetailPanel
      key={selectedResource.id}
      resource={selectedResource}
      onClose={onPaneClick}
    />
  ) : undefined;

  const isEmpty = !model || (model.counts.networks === 0 && model.counts.gateways === 0);

  return (
    <div style={{ height: 'calc(100vh - 220px)', display: 'flex', flexDirection: 'column' }}>
      {toolbar}
      {data?.vpcPending && <Alert variant={AlertVariant.info} title="Loading VPC data…" isInline isPlain />}
      {data?.vpcError && (
        <Alert variant={AlertVariant.warning} title="VPC data unavailable" isInline>
          Showing cluster data only. VPC details are missing until the VPC answers again.
        </Alert>
      )}
      {vmRef !== '' && (
        <Alert variant={AlertVariant.info} title="Ignored ?vm= value: expected namespace/name" isInline isPlain />
      )}
      {error && data && (
        <Alert variant={AlertVariant.warning} title="Could not refresh the topology" isInline>
          {error}
        </Alert>
      )}
      {isEmpty ? (
        <Alert variant={AlertVariant.info} title="No VPC networking resources found" isInline>
          Create a CUDN or a VPCNetworkGateway to populate the topology.
        </Alert>
      ) : focusIds !== null && focusIds.size === 0 ? (
        <EmptyState>
          <EmptyStateHeader titleText="No problems found" headingLevel="h3" />
          <EmptyStateBody>No network, gateway or VM is blocked or has a warning. Turn off Focus on problems to see the map.</EmptyStateBody>
        </EmptyState>
      ) : (
        <Drawer isExpanded={!!selectedResource}>
          <DrawerContent panelContent={drawerPanel}>
            <div style={{ flex: 1, minHeight: 400 }}>
              <ReactFlow
                nodes={displayNodes}
                edges={displayEdges}
                onNodeClick={onNodeClick}
                onPaneClick={onPaneClick}
                nodeTypes={memoizedNodeTypes}
                fitView
                fitViewOptions={{ padding: 0.15, maxZoom: 1 }}
                nodesDraggable={false}
                nodesConnectable={false}
                minZoom={0.1}
                maxZoom={2}
                proOptions={{ hideAttribution: true }}
              >
                <Controls />
                <Panel position="top-right">{colourKey}</Panel>
                <Background variant={BackgroundVariant.Dots} gap={20} size={1} color="#333" />
              </ReactFlow>
            </div>
          </DrawerContent>
        </Drawer>
      )}
    </div>
  );
};

export const TopologyViewer: React.FC = () => {
  return (
    <ReactFlowProvider>
      <TopologyViewerInner />
    </ReactFlowProvider>
  );
};
