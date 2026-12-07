package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/informers"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow"
)

var (
	vmiGVR = schema.GroupVersionResource{Group: "kubevirt.io", Version: "v1", Resource: "virtualmachineinstances"}
	vvmGVR = schema.GroupVersionResource{Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Resource: "vpcvirtualmachines"}
)

// syncTimeout bounds the wait for a watch to sync. A missing VM instance
// type or missing access otherwise hangs the start with no error.
const syncTimeout = 2 * time.Minute

// informerConfig says what to watch.
type informerConfig struct {
	Kube          kubernetes.Interface
	Dynamic       dynamic.Interface
	AgentNS       string // namespace of the agent pods
	AgentSelector string // label selector of the agent pods
}

// nodeHandler receives node events.
type nodeHandler interface {
	upsert(*corev1.Node)
	remove(name string)
}

// informerHandlers receive the watch events.
type informerHandlers struct {
	Agents   *agentTracker
	Nodes    nodeHandler
	VMIs     *vmiTracker
	Coverage *flow.Coverage
	Now      func() time.Time
}

// startInformers starts the agent pod, node, VPCVirtualMachine and VM
// instance watches, in that order, and waits for each to sync: its cache
// filled and its handler run for every listed object. Agent pods go first so
// that, at start, a node's Ready agent is known before the node itself, and
// no zero-length "no agent" gap is recorded. VPCVirtualMachines go before VM
// instances so their addresses are known when each instance is first seen.
func startInformers(ctx context.Context, cfg informerConfig, h informerHandlers) error {
	pods := informers.NewSharedInformerFactoryWithOptions(cfg.Kube, 0,
		informers.WithNamespace(cfg.AgentNS),
		informers.WithTweakListOptions(func(o *metav1.ListOptions) { o.LabelSelector = cfg.AgentSelector }))
	podInf := pods.Core().V1().Pods().Informer()
	podReg, err := podInf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { h.Agents.upsert(obj.(*corev1.Pod)) },
		UpdateFunc: func(_, obj any) { h.Agents.upsert(obj.(*corev1.Pod)) },
		DeleteFunc: func(obj any) { h.Agents.remove(deletedKey(obj)) },
	})
	if err != nil {
		return err
	}
	pods.Start(ctx.Done())
	if !waitSynced(ctx, podInf, podReg) {
		return fmt.Errorf("agent pod watch (namespace %s, selector %s) did not sync within %s; check the collector's access to pods", cfg.AgentNS, cfg.AgentSelector, syncTimeout)
	}

	nodes := informers.NewSharedInformerFactory(cfg.Kube, 0)
	nodeInf := nodes.Core().V1().Nodes().Informer()
	nodeReg, err := nodeInf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { h.Nodes.upsert(obj.(*corev1.Node)) },
		UpdateFunc: func(_, obj any) { h.Nodes.upsert(obj.(*corev1.Node)) },
		DeleteFunc: func(obj any) { h.Nodes.remove(deletedKey(obj)) },
	})
	if err != nil {
		return err
	}
	nodes.Start(ctx.Done())
	if !waitSynced(ctx, nodeInf, nodeReg) {
		return fmt.Errorf("node watch did not sync within %s; check the collector's access to nodes", syncTimeout)
	}

	dyn := dynamicinformer.NewDynamicSharedInformerFactory(cfg.Dynamic, 0)
	vvmInf := dyn.ForResource(vvmGVR).Informer()
	vvmReg, err := vvmInf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { h.VMIs.upsertVVM(obj.(*unstructured.Unstructured)) },
		UpdateFunc: func(_, obj any) { h.VMIs.upsertVVM(obj.(*unstructured.Unstructured)) },
		DeleteFunc: func(obj any) { h.VMIs.removeVVM(deletedKey(obj)) },
	})
	if err != nil {
		return err
	}
	dyn.Start(ctx.Done())
	if !waitSynced(ctx, vvmInf, vvmReg) {
		return fmt.Errorf("VPCVirtualMachine watch did not sync within %s; check the collector may list vpcvirtualmachines", syncTimeout)
	}

	vmis := dynamicinformer.NewDynamicSharedInformerFactory(cfg.Dynamic, 0)
	vmiInf := vmis.ForResource(vmiGVR).Informer()
	vmiReg, err := vmiInf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(obj any) { h.VMIs.upsert(obj.(*unstructured.Unstructured)) },
		UpdateFunc: func(_, obj any) { h.VMIs.upsert(obj.(*unstructured.Unstructured)) },
		DeleteFunc: func(obj any) { h.VMIs.remove(deletedKey(obj)) },
	})
	if err != nil {
		return err
	}
	vmis.Start(ctx.Done())
	if !waitSynced(ctx, vmiInf, vmiReg) {
		return fmt.Errorf("VM instance watch did not sync within %s; check that KubeVirt is installed and the collector may list virtualmachineinstances", syncTimeout)
	}
	// The node list comes from the watch's own cache, not from handler
	// state, so a node is never taken as deleted just because its event
	// has not been handled.
	reconcile(h, nodeInf.GetStore().ListKeys())
	return nil
}

// waitSynced waits for the informer's cache and for its handler to have
// seen every object in it. The cache alone says nothing about the handler.
func waitSynced(ctx context.Context, inf cache.SharedIndexInformer, reg cache.ResourceEventHandlerRegistration) bool {
	sctx, cancel := context.WithTimeout(ctx, syncTimeout)
	defer cancel()
	return cache.WaitForCacheSync(sctx.Done(), inf.HasSynced, reg.HasSynced)
}

// reconcile corrects coverage state replayed from the file once all watches
// have synced. A VM that stopped, or an agent pod that went away, while no
// collector ran sends no event now, so without this a node could stay marked
// as covered, or as running a VM it no longer has. Coverage ignores states
// it already holds, so this is harmless on a fresh file. A node is marked
// not Ready only if coverage still thinks it is, so a node that never had an
// agent keeps its "no agent" reason.
//
// A node in the coverage file that the node watch does not list was deleted
// while no collector ran; it is removed from coverage as of now.
func reconcile(h informerHandlers, nodes []string) {
	now := h.Now()
	listed := map[string]bool{}
	for _, node := range nodes {
		listed[node] = true
	}
	for _, node := range h.Coverage.Nodes() {
		if !listed[node] {
			h.Coverage.NodeGone(node, now)
		}
	}
	for _, node := range nodes {
		if !h.VMIs.hasManaged(node) {
			h.Coverage.HasManagedVM(node, false, now)
		}
		if !h.Agents.known(node) && h.Coverage.Ready(node) {
			h.Coverage.AgentReady(node, false, now)
		}
	}
}

// deletedKey returns the "namespace/name" (or "name") key of a deleted
// object, including one the watch only saw as a tombstone.
func deletedKey(obj any) string {
	key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj)
	if err != nil {
		return ""
	}
	return key
}

// nodeSubnetsAnnotation lists a node's OVN pod subnets, as
// {"default":["10.128.2.0/23"]} or, in older releases, {"default":"10.128.2.0/23"}.
const nodeSubnetsAnnotation = "k8s.ovn.org/node-subnets"

// nodeTracker keeps the node address map and tells coverage which workers
// exist and which were removed.
type nodeTracker struct {
	addrs  *nodeAddrs
	cov    *flow.Coverage
	agents *agentTracker // optional: forgets a removed node's agent
	now    func() time.Time
}

func (n *nodeTracker) upsert(node *corev1.Node) {
	var addrs []netip.Addr
	for _, a := range node.Status.Addresses {
		if a.Type != corev1.NodeInternalIP {
			continue
		}
		if ip, err := netip.ParseAddr(a.Address); err == nil {
			addrs = append(addrs, ip.Unmap())
		}
	}
	n.addrs.set(node.Name, addrs, podSubnets(node.Annotations[nodeSubnetsAnnotation]))
	n.cov.NodeSeen(node.Name, n.now())
	if n.agents != nil {
		n.agents.nodeBack(node.Name)
	}
}

// remove ends a deleted node's tracking. Its gaps before now stay.
func (n *nodeTracker) remove(name string) {
	n.addrs.remove(name)
	n.cov.NodeGone(name, n.now())
	if n.agents != nil {
		n.agents.nodeGone(name)
	}
}

// podSubnets reads every CIDR in the node-subnets annotation. Anything it
// cannot parse is skipped.
func podSubnets(ann string) []netip.Prefix {
	if ann == "" {
		return nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal([]byte(ann), &m) != nil {
		return nil
	}
	var out []netip.Prefix
	for _, raw := range m {
		var list []string
		if json.Unmarshal(raw, &list) != nil {
			var one string
			if json.Unmarshal(raw, &one) != nil {
				continue
			}
			list = []string{one}
		}
		for _, c := range list {
			if p, err := netip.ParsePrefix(c); err == nil {
				out = append(out, p.Masked())
			}
		}
	}
	return out
}

// agentStatus is one worker's agent, as /v1/status shows it.
type agentStatus struct {
	Node  string    `json:"node"`
	Ready bool      `json:"ready"`
	Since time.Time `json:"since"`
}

type agentPodState struct {
	node   string
	hostIP string
	ready  bool
	since  time.Time // the Ready condition's last transition
}

// agentTracker follows agent pod readiness per pod and reports it per node.
// A node's agent is Ready while any of its agent pods is Ready, so in a
// rolling update the old pod's delete does not mark a covered node as down.
type agentTracker struct {
	mu    sync.Mutex
	cov   *flow.Coverage
	now   func() time.Time
	pods  map[string]agentPodState // by namespace/name
	nodes map[string]agentStatus
	gone  map[string]bool // removed nodes, left out until seen again
}

func newAgentTracker(cov *flow.Coverage, now func() time.Time) *agentTracker {
	return &agentTracker{cov: cov, now: now, pods: map[string]agentPodState{}, nodes: map[string]agentStatus{}, gone: map[string]bool{}}
}

func (a *agentTracker) upsert(p *corev1.Pod) {
	key := p.Namespace + "/" + p.Name
	a.mu.Lock()
	defer a.mu.Unlock()
	old, had := a.pods[key]
	if p.Spec.NodeName == "" {
		delete(a.pods, key)
	} else {
		st := agentPodState{node: p.Spec.NodeName, hostIP: p.Status.HostIP}
		for _, c := range p.Status.Conditions {
			if c.Type == corev1.PodReady {
				st.ready = c.Status == corev1.ConditionTrue
				st.since = c.LastTransitionTime.UTC()
			}
		}
		a.pods[key] = st
		a.recompute(st.node)
	}
	if had && old.node != p.Spec.NodeName {
		a.recompute(old.node)
	}
}

func (a *agentTracker) remove(key string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	old, had := a.pods[key]
	if !had {
		return
	}
	delete(a.pods, key)
	a.recompute(old.node)
}

// recompute derives the node's agent state from its pods and tells coverage
// when it changes. Call with a.mu held.
func (a *agentTracker) recompute(node string) {
	if a.gone[node] {
		return
	}
	now := a.now().UTC()
	st := agentStatus{Node: node}
	for _, p := range a.pods {
		if p.node != node || !p.ready {
			continue
		}
		if !st.Ready || p.since.Before(st.Since) {
			st.Since = p.since
		}
		st.Ready = true
	}
	prev, known := a.nodes[node]
	if !st.Ready {
		st.Since = now
		if known && !prev.Ready {
			st.Since = prev.Since
		}
	}
	a.nodes[node] = st
	if !known || prev.Ready != st.Ready {
		a.cov.AgentReady(node, st.Ready, now)
	}
}

func (a *agentTracker) list() []agentStatus {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]agentStatus, 0, len(a.nodes))
	for _, s := range a.nodes {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Node < out[j].Node })
	return out
}

// nodeGone drops a removed node from the list. Its agent pods' later
// deletes change nothing.
func (a *agentTracker) nodeGone(node string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.gone[node] = true
	delete(a.nodes, node)
}

// nodeBack tracks a node again once it is seen.
func (a *agentTracker) nodeBack(node string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.gone[node] {
		delete(a.gone, node)
		a.recompute(node)
	}
}

// agentTarget is a Ready agent pod and the host it listens on.
type agentTarget struct{ key, node, hostIP string }

// readyPods lists the Ready agent pods of tracked nodes.
func (a *agentTracker) readyPods() []agentTarget {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []agentTarget
	for key, p := range a.pods {
		if p.ready && !a.gone[p.node] {
			out = append(out, agentTarget{key: key, node: p.node, hostIP: p.hostIP})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].key < out[j].key })
	return out
}

// readyOn reports whether the node has a Ready agent pod now.
func (a *agentTracker) readyOn(node string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.nodes[node].Ready
}

// known reports whether any agent pod has been seen on the node.
func (a *agentTracker) known(node string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	_, ok := a.nodes[node]
	return ok
}

func (a *agentTracker) podCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.pods)
}

// vmiTracker feeds the VM index from VM instance status, and from the
// operator's VPCVirtualMachine records for addresses the guest does not
// report (ruling 22). It tells coverage which nodes run a managed VM, and
// remembers the managed networks of each VM that have no known address.
type vmiTracker struct {
	mu      sync.Mutex
	index   *flow.VMIndex
	cov     *flow.Coverage
	now     func() time.Time
	managed map[string]string // namespace/name -> node, for VMIs with a managed interface
	perNode map[string]int
	last    map[string]*unstructured.Unstructured // namespace/name -> the VMI as last seen
	vvms    map[string]vvmAddrs                   // namespace/VM name -> the vvm's addresses
	vvmVM   map[string]string                     // vvm namespace/name -> namespace/VM name
	unknown map[string][]string                   // namespace/name -> networks with no known address
	// internal are flowMonitoring.internalRanges: a VM address inside them
	// loses its traffic with other internal addresses in the agent's filter.
	internal   []netip.Prefix
	inInternal map[string][]string // namespace/name -> "address" inside the ranges
}

// vvmAddrs is a VPCVirtualMachine's addresses per network name (the VM's
// spec network name).
type vvmAddrs map[string][]netip.Addr

func newVMITracker(index *flow.VMIndex, cov *flow.Coverage, now func() time.Time) *vmiTracker {
	return &vmiTracker{index: index, cov: cov, now: now, managed: map[string]string{}, perNode: map[string]int{},
		last: map[string]*unstructured.Unstructured{}, vvms: map[string]vvmAddrs{}, vvmVM: map[string]string{},
		unknown: map[string][]string{}, inInternal: map[string][]string{}}
}

func (v *vmiTracker) upsert(u *unstructured.Unstructured) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.last[u.GetNamespace()+"/"+u.GetName()] = u
	v.observe(u)
}

// observe feeds one VMI to the index. Call with v.mu held.
func (v *vmiTracker) observe(u *unstructured.Unstructured) {
	at := v.now().UTC()
	key := u.GetNamespace() + "/" + u.GetName()
	extra, isVVM := v.vvms[key]
	snap, managed, unknown := vmiSnapshot(u, at, extra)
	snap.VMRef.VVM = isVVM
	v.index.Observe(snap)
	if len(unknown) > 0 {
		v.unknown[key] = unknown
	} else {
		delete(v.unknown, key)
	}
	v.checkInternal(key, snap)
	node := ""
	if managed {
		node = snap.Node
	}
	v.setNode(key, node, at)
}

// checkInternal notes the VM's addresses inside the internal ranges. Call
// with v.mu held.
func (v *vmiTracker) checkInternal(key string, snap flow.VMISnapshot) {
	var in []string
	for _, ifc := range snap.Interfaces {
		for _, a := range ifc.Addrs {
			for _, p := range v.internal {
				if p.Contains(a) {
					in = append(in, a.String())
					break
				}
			}
		}
	}
	if len(in) > 0 {
		v.inInternal[key] = in
	} else {
		delete(v.inInternal, key)
	}
}

// upsertVVM records a VPCVirtualMachine's addresses: each network's status
// address, or the static address in its spec. The VM it made is named by
// status.virtualMachineName (the vvm's own name until it is set).
func (v *vmiTracker) upsertVVM(u *unstructured.Unstructured) {
	ns := u.GetNamespace()
	vm, _, _ := unstructured.NestedString(u.Object, "status", "virtualMachineName")
	if vm == "" {
		vm = u.GetName()
	}
	addrs := vvmAddrs{}
	specNets, _, _ := unstructured.NestedSlice(u.Object, "spec", "networks")
	for _, n := range specNets {
		m, ok := n.(map[string]any)
		if !ok {
			continue
		}
		name, _, _ := unstructured.NestedString(m, "name")
		static, _, _ := unstructured.NestedString(m, "ipConfig", "address")
		if name != "" && static != "" {
			addrs[name] = append(addrs[name], parseAddrs([]string{static})...)
		}
	}
	stNets, _, _ := unstructured.NestedSlice(u.Object, "status", "networks")
	for _, n := range stNets {
		m, ok := n.(map[string]any)
		if !ok {
			continue
		}
		name, _, _ := unstructured.NestedString(m, "name")
		ip, _, _ := unstructured.NestedString(m, "ip")
		if name != "" && ip != "" {
			addrs[name] = append(parseAddrs([]string{ip}), addrs[name]...)
		}
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	vvmKey, vmKey := ns+"/"+u.GetName(), ns+"/"+vm
	if old, ok := v.vvmVM[vvmKey]; ok && old != vmKey {
		delete(v.vvms, old)
		v.reobserve(old)
	}
	v.vvmVM[vvmKey] = vmKey
	v.vvms[vmKey] = addrs
	v.reobserve(vmKey)
}

func (v *vmiTracker) removeVVM(key string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	vmKey, ok := v.vvmVM[key]
	if !ok {
		return
	}
	delete(v.vvmVM, key)
	delete(v.vvms, vmKey)
	v.reobserve(vmKey)
}

// reobserve feeds the VMI again after its vvm changed. Call with v.mu held.
func (v *vmiTracker) reobserve(vmKey string) {
	if u := v.last[vmKey]; u != nil {
		v.observe(u)
	}
}

// unknownFor lists the VM's managed networks ("ns/name") that have no known
// address from any source, so its traffic there cannot be shown.
func (v *vmiTracker) unknownFor(ns, name string) []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]string{}, v.unknown[ns+"/"+name]...)
}

// internalAddresses lists, in order, "ns/name address" for every VM address
// inside the internal ranges.
func (v *vmiTracker) internalAddresses() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := []string{}
	for key, addrs := range v.inInternal {
		for _, a := range addrs {
			out = append(out, key+" "+a)
		}
	}
	sort.Strings(out)
	return out
}

func (v *vmiTracker) hasManaged(node string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.perNode[node] > 0
}

func (v *vmiTracker) remove(key string) {
	ns, name, ok := strings.Cut(key, "/")
	if !ok {
		return
	}
	at := v.now().UTC()
	v.mu.Lock()
	defer v.mu.Unlock()
	v.index.Forget(ns, name, at)
	delete(v.last, key)
	delete(v.unknown, key)
	delete(v.inInternal, key)
	v.setNode(key, "", at)
}

// setNode moves a VMI's managed-VM count to node ("" = none) and tells
// coverage when a node gains its first or loses its last managed VM. Call
// with v.mu held.
func (v *vmiTracker) setNode(key, node string, at time.Time) {
	old := v.managed[key]
	if old == node {
		return
	}
	if old != "" {
		v.perNode[old]--
		if v.perNode[old] == 0 {
			delete(v.perNode, old)
			v.cov.HasManagedVM(old, false, at)
		}
		delete(v.managed, key)
	}
	if node != "" {
		v.managed[key] = node
		v.perNode[node]++
		if v.perNode[node] == 1 {
			v.cov.HasManagedVM(node, true, at)
		}
	}
}

// vmiSnapshot reads the managed interfaces of a VM instance: those whose
// network in spec.networks is a Multus network (not the pod network, and not
// a Multus network standing in for it). Each interface's Network is the
// network attachment as "namespace/name", in the VMI's namespace when the
// name has no namespace. Its addresses are what the instance status reports
// (filled by the guest agent) and, for a VM made by a VPCVirtualMachine, the
// addresses the operator gave it (extra, by spec network name). A VMI that
// has stopped, or has no node yet, has no addresses. managed is true when the
// VMI runs on a node with at least one managed interface; unknown lists, in
// order, the managed networks of a running VMI with no known address.
func vmiSnapshot(u *unstructured.Unstructured, at time.Time, extra vvmAddrs) (snap flow.VMISnapshot, managed bool, unknown []string) {
	ns := u.GetNamespace()
	snap = flow.VMISnapshot{VMRef: flow.VMRef{Namespace: ns, Name: u.GetName()}, At: at}
	node, _, _ := unstructured.NestedString(u.Object, "status", "nodeName")
	phase, _, _ := unstructured.NestedString(u.Object, "status", "phase")
	if node == "" || phase == "Succeeded" || phase == "Failed" {
		return snap, false, nil
	}
	snap.Node = node

	type managedNet struct{ name, nad string }
	var nets []managedNet
	networks, _, _ := unstructured.NestedSlice(u.Object, "spec", "networks")
	for _, n := range networks {
		m, ok := n.(map[string]any)
		if !ok {
			continue
		}
		name, _, _ := unstructured.NestedString(m, "name")
		nad, _, _ := unstructured.NestedString(m, "multus", "networkName")
		isDefault, _, _ := unstructured.NestedBool(m, "multus", "default")
		if name == "" || nad == "" || isDefault {
			continue
		}
		if !strings.Contains(nad, "/") {
			nad = ns + "/" + nad
		}
		nets = append(nets, managedNet{name, nad})
	}

	reported := map[string][]string{} // spec network name -> status addresses
	ifaces, _, _ := unstructured.NestedSlice(u.Object, "status", "interfaces")
	for _, i := range ifaces {
		m, ok := i.(map[string]any)
		if !ok {
			continue
		}
		name, _, _ := unstructured.NestedString(m, "name")
		if list, ok, _ := unstructured.NestedStringSlice(m, "ipAddresses"); ok {
			reported[name] = append(reported[name], list...)
		}
		if one, _, _ := unstructured.NestedString(m, "ipAddress"); one != "" {
			reported[name] = append(reported[name], one)
		}
	}
	for _, n := range nets {
		addrs := parseAddrs(reported[n.name])
		for _, a := range extra[n.name] {
			if !containsAddr(addrs, a) {
				addrs = append(addrs, a)
			}
		}
		snap.Interfaces = append(snap.Interfaces, flow.VMIInterface{Network: n.nad, Addrs: addrs})
		if len(addrs) == 0 {
			unknown = append(unknown, n.nad)
		}
	}
	sort.Strings(unknown)
	return snap, len(nets) > 0, unknown
}

func containsAddr(list []netip.Addr, a netip.Addr) bool {
	for _, x := range list {
		if x == a {
			return true
		}
	}
	return false
}

// parseAddrs parses the addresses KubeVirt reports, with or without a prefix
// length, dropping duplicates, link-local addresses and anything unparsable.
func parseAddrs(raw []string) []netip.Addr {
	var out []netip.Addr
	seen := map[netip.Addr]bool{}
	for _, s := range raw {
		a, err := netip.ParseAddr(s)
		if err != nil {
			p, perr := netip.ParsePrefix(s)
			if perr != nil {
				continue
			}
			a = p.Addr()
		}
		a = a.Unmap()
		if a.IsLinkLocalUnicast() || a.IsUnspecified() || seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	return out
}
