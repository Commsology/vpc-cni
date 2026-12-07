package main

import (
	"context"
	"net/netip"
	"path/filepath"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow"
)

var t0 = time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)

func openTestCoverage(t *testing.T) *flow.Coverage {
	t.Helper()
	c, err := flow.OpenCoverage(filepath.Join(t.TempDir(), "coverage.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

// clock is a settable time source.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func testVMI(ns, name, node string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kubevirt.io/v1",
		"kind":       "VirtualMachineInstance",
		"metadata":   map[string]any{"namespace": ns, "name": name},
		"spec": map[string]any{
			"networks": []any{
				map[string]any{"name": "default", "pod": map[string]any{}},
				map[string]any{"name": "net1", "multus": map[string]any{"networkName": "localnet-a"}},
				map[string]any{"name": "net2", "multus": map[string]any{"networkName": "other/l2"}},
			},
		},
		"status": map[string]any{
			"phase":    "Running",
			"nodeName": node,
			"interfaces": []any{
				map[string]any{"name": "default", "ipAddress": "10.128.0.5", "ipAddresses": []any{"10.128.0.5"}},
				map[string]any{"name": "net1", "ipAddress": "10.250.3.11", "ipAddresses": []any{"10.250.3.11", "fe80::1"}},
				map[string]any{"name": "net2", "ipAddresses": []any{"192.168.10.5"}},
			},
		},
	}}
}

func agentPod(name, node string, ready bool, since time.Time) *corev1.Pod {
	status := corev1.ConditionFalse
	if ready {
		status = corev1.ConditionTrue
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "flows", Name: name,
			Labels: map[string]string{"app.kubernetes.io/component": "flow-agent"}},
		Spec: corev1.PodSpec{NodeName: node},
		Status: corev1.PodStatus{Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: status, LastTransitionTime: metav1.NewTime(since)},
		}},
	}
}

type testWorld struct {
	index  *flow.VMIndex
	cov    *flow.Coverage
	nodes  *nodeAddrs
	agents *agentTracker
	vmis   *vmiTracker
	clock  *clock
	kube   *kubefake.Clientset
	dyn    *dynamicfake.FakeDynamicClient
}

func startTestInformers(t *testing.T, kubeObjs []runtime.Object, vmis ...runtime.Object) *testWorld {
	t.Helper()
	return startTestInformersWith(t, openTestCoverage(t), kubeObjs, vmis...)
}

func startTestInformersWith(t *testing.T, cov *flow.Coverage, kubeObjs []runtime.Object, vmis ...runtime.Object) *testWorld {
	t.Helper()
	w := &testWorld{
		index: flow.NewVMIndex(),
		cov:   cov,
		nodes: newNodeAddrs(),
		clock: &clock{t: t0},
		kube:  kubefake.NewSimpleClientset(kubeObjs...),
		dyn: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{vmiGVR: "VirtualMachineInstanceList", vvmGVR: "VPCVirtualMachineList"}, vmis...),
	}
	w.agents = newAgentTracker(w.cov, w.clock.now)
	w.vmis = newVMITracker(w.index, w.cov, w.clock.now)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	err := startInformers(ctx, w.config(), w.handlers(nil))
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *testWorld) config() informerConfig {
	return informerConfig{
		Kube:          w.kube,
		Dynamic:       w.dyn,
		AgentNS:       "flows",
		AgentSelector: "app.kubernetes.io/component=flow-agent",
	}
}

// handlers wires the trackers; wrap, if set, wraps the node handler.
func (w *testWorld) handlers(wrap func(nodeHandler) nodeHandler) informerHandlers {
	var nodes nodeHandler = &nodeTracker{addrs: w.nodes, cov: w.cov, agents: w.agents, now: w.clock.now}
	if wrap != nil {
		nodes = wrap(nodes)
	}
	return informerHandlers{
		Agents:   w.agents,
		Nodes:    nodes,
		VMIs:     w.vmis,
		Coverage: w.cov,
		Now:      w.clock.now,
	}
}

func TestInformers_VMIStatusFeedsIndex(t *testing.T) {
	w := startTestInformers(t,
		[]runtime.Object{testNode("n1", "10.240.0.21"), agentPod("agent-a", "n1", true, t0)},
		testVMI("vms", "tf-b", "n1"))

	h := w.index.Lookup(netip.MustParseAddr("10.250.3.11"), t0)
	if len(h) != 1 || h[0].Ref != (flow.VMRef{Namespace: "vms", Name: "tf-b", Network: "vms/localnet-a"}) || h[0].Node != "n1" {
		t.Errorf("10.250.3.11 = %+v, want vms/tf-b on vms/localnet-a, n1", h)
	}
	h = w.index.Lookup(netip.MustParseAddr("192.168.10.5"), t0)
	if len(h) != 1 || h[0].Ref.Network != "other/l2" {
		t.Errorf("192.168.10.5 = %+v, want network other/l2", h)
	}
	if len(w.index.Lookup(netip.MustParseAddr("10.128.0.5"), t0)) != 0 {
		t.Error("the pod network address must not be indexed")
	}
	if len(w.index.Lookup(netip.MustParseAddr("fe80::1"), t0)) != 0 {
		t.Error("a link-local address must not be indexed")
	}

	// The node now runs a managed VM, so a Ready agent that sends nothing
	// for 3 minutes is a gap.
	gaps := w.cov.Gaps(t0, t0.Add(5*time.Minute))
	if len(gaps) != 1 || gaps[0].Node != "n1" || gaps[0].Reason != flow.ReasonSilent {
		t.Errorf("gaps = %+v, want one %q gap on n1", gaps, flow.ReasonSilent)
	}

	// The VM stops: its addresses close and the node has no managed VM.
	w.clock.set(t0.Add(time.Minute))
	if err := w.dyn.Resource(vmiGVR).Namespace("vms").Delete(context.Background(), "tf-b", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the deleted VM to leave the index", func() bool {
		return len(w.index.Lookup(netip.MustParseAddr("10.250.3.11"), t0.Add(2*time.Minute))) == 0
	})
	if len(w.index.Lookup(netip.MustParseAddr("10.250.3.11"), t0)) != 1 {
		t.Error("history before the delete must stay")
	}
	if gaps := w.cov.Gaps(t0.Add(time.Minute), t0.Add(10*time.Minute)); len(gaps) != 0 {
		t.Errorf("gaps after the VM left = %+v, want none", gaps)
	}
}

func TestInformers_AgentPodReadinessFeedsCoverage(t *testing.T) {
	other := agentPod("not-an-agent", "n1", false, t0)
	other.Labels = map[string]string{"app": "something-else"}
	w := startTestInformers(t, []runtime.Object{
		testNode("n1", "10.240.0.21"),
		testNode("n2", "10.240.0.22"),
		agentPod("agent-a", "n1", false, t0),
		other,
	})

	if node, ok := w.nodes.lookup(netip.MustParseAddr("10.240.0.22")); !ok || node != "n2" {
		t.Errorf("node for 10.240.0.22 = %q (ok %v), want n2", node, ok)
	}
	gaps := w.cov.Gaps(t0, t0.Add(time.Minute))
	byNode := map[string]string{}
	for _, g := range gaps {
		byNode[g.Node] = g.Reason
	}
	if byNode["n1"] != flow.ReasonNotReady || byNode["n2"] != flow.ReasonNoAgent || len(gaps) != 2 {
		t.Errorf("gaps = %+v, want n1 %q and n2 %q", gaps, flow.ReasonNotReady, flow.ReasonNoAgent)
	}

	// The agent becomes Ready at t0+1m: the n1 gap ends there.
	w.clock.set(t0.Add(time.Minute))
	ctx := context.Background()
	if _, err := w.kube.CoreV1().Pods("flows").Update(ctx, agentPod("agent-a", "n1", true, t0.Add(time.Minute)), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "n1's agent to be Ready", func() bool {
		for _, a := range w.agents.list() {
			if a.Node == "n1" && a.Ready {
				return true
			}
		}
		return false
	})

	// A rolling update: the new pod is Ready before the old one is deleted.
	w.clock.set(t0.Add(2 * time.Minute))
	if _, err := w.kube.CoreV1().Pods("flows").Create(ctx, agentPod("agent-b", "n1", true, t0.Add(2*time.Minute)), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the new agent pod to be seen", func() bool { return w.agents.podCount() == 2 })
	if err := w.kube.CoreV1().Pods("flows").Delete(ctx, "agent-a", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the old agent pod to be gone", func() bool { return w.agents.podCount() == 1 })

	for _, g := range w.cov.Gaps(t0, t0.Add(5*time.Minute)) {
		if g.Node != "n1" {
			continue
		}
		if g.Reason != flow.ReasonNotReady || !g.From.Equal(t0) || !g.To.Equal(t0.Add(time.Minute)) {
			t.Errorf("n1 gap = %+v, want only %q from t0 to t0+1m", g, flow.ReasonNotReady)
		}
	}
	agents := w.agents.list()
	if len(agents) != 1 || agents[0].Node != "n1" || !agents[0].Ready || !agents[0].Since.Equal(t0.Add(2*time.Minute)) {
		t.Errorf("agents = %+v, want n1 Ready since t0+2m (the remaining pod)", agents)
	}
}

func TestInformers_ReconcilesCoverageAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "coverage.jsonl")
	before, err := flow.OpenCoverage(path)
	if err != nil {
		t.Fatal(err)
	}
	// The previous collector saw a Ready agent and a managed VM on n1. Both
	// went away while no collector was running.
	before.NodeSeen("n1", t0.Add(-20*time.Minute))
	before.AgentReady("n1", true, t0.Add(-20*time.Minute))
	before.HasManagedVM("n1", true, t0.Add(-20*time.Minute))
	before.RecordFrom("n1", t0.Add(-time.Minute))
	_ = before.Close()

	cov, err := flow.OpenCoverage(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cov.Close() })
	startTestInformersWith(t, cov, []runtime.Object{testNode("n1", "10.240.0.21")})

	gaps := cov.Gaps(t0, t0.Add(10*time.Minute))
	if len(gaps) != 1 || gaps[0].Node != "n1" || gaps[0].Reason == flow.ReasonSilent || !gaps[0].From.Equal(t0) {
		t.Errorf("gaps = %+v, want one gap on n1 from t0 for the missing agent, not a silence", gaps)
	}
}

func TestInformers_NodeDeleteEndsCoverage(t *testing.T) {
	w := startTestInformers(t, []runtime.Object{
		testNode("n1", "10.240.0.21"),
		agentPod("agent-a", "n1", false, t0),
	})
	w.clock.set(t0.Add(5 * time.Minute))
	ctx := context.Background()
	if err := w.kube.CoreV1().Nodes().Delete(ctx, "n1", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the node to leave the address map", func() bool {
		_, ok := w.nodes.lookup(netip.MustParseAddr("10.240.0.21"))
		return !ok
	})
	// Its agent pod goes after it.
	w.clock.set(t0.Add(6 * time.Minute))
	if err := w.kube.CoreV1().Pods("flows").Delete(ctx, "agent-a", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the agent pod to be gone", func() bool { return w.agents.podCount() == 0 })

	gaps := w.cov.Gaps(t0, t0.Add(time.Hour))
	if len(gaps) != 1 || !gaps[0].To.Equal(t0.Add(5*time.Minute)) {
		t.Errorf("gaps = %+v, want one gap ending when n1 was deleted", gaps)
	}
	if a := w.agents.list(); len(a) != 0 {
		t.Errorf("agents = %+v, want the deleted node gone from the list", a)
	}
}

func TestInformers_NodeDeletedWhileDownIsGoneAfterSync(t *testing.T) {
	path := filepath.Join(t.TempDir(), "coverage.jsonl")
	before, err := flow.OpenCoverage(path)
	if err != nil {
		t.Fatal(err)
	}
	before.NodeSeen("n1", t0.Add(-20*time.Minute))
	before.NodeSeen("n2", t0.Add(-20*time.Minute))
	_ = before.Close()

	cov, err := flow.OpenCoverage(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cov.Close() })
	// n2 was deleted while no collector ran.
	startTestInformersWith(t, cov, []runtime.Object{testNode("n1", "10.240.0.21")})

	for _, g := range cov.Gaps(t0, t0.Add(time.Hour)) {
		if g.Node == "n2" {
			t.Errorf("gap %+v on n2 after the sync, want none: n2 no longer exists", g)
		}
	}
	if got := cov.Nodes(); len(got) != 1 || got[0] != "n1" {
		t.Errorf("Nodes = %v, want [n1]", got)
	}
}

// heldNodes holds node events back until released, as a slow handler would.
type heldNodes struct {
	inner   nodeHandler
	release chan struct{}
}

func (h heldNodes) upsert(n *corev1.Node) { <-h.release; h.inner.upsert(n) }
func (h heldNodes) remove(name string)    { <-h.release; h.inner.remove(name) }

func TestInformers_ReconcileUsesStoreNotHandlerState(t *testing.T) {
	cov := openTestCoverage(t)
	// The previous collector tracked n1 with a Ready agent.
	cov.NodeSeen("n1", t0.Add(-time.Hour))
	cov.AgentReady("n1", true, t0.Add(-time.Hour))

	w := &testWorld{
		index: flow.NewVMIndex(),
		cov:   cov,
		nodes: newNodeAddrs(),
		clock: &clock{t: t0},
		kube:  kubefake.NewSimpleClientset(testNode("n1", "10.240.0.21"), agentPod("agent-a", "n1", true, t0.Add(-time.Hour))),
		dyn: dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(),
			map[schema.GroupVersionResource]string{vmiGVR: "VirtualMachineInstanceList", vvmGVR: "VPCVirtualMachineList"}),
	}
	w.agents = newAgentTracker(w.cov, w.clock.now)
	w.vmis = newVMITracker(w.index, w.cov, w.clock.now)
	release := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		done <- startInformers(ctx, w.config(), w.handlers(func(n nodeHandler) nodeHandler {
			return heldNodes{inner: n, release: release}
		}))
	}()
	// The node watch has synced its cache, but its handler has not run.
	time.Sleep(1500 * time.Millisecond)
	w.clock.set(t0.Add(time.Minute))
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if got := w.nodes.names(); len(got) != 1 || got[0] != "n1" {
		t.Errorf("node addresses = %v, want n1: startInformers returns after the handler ran", got)
	}
	if got := cov.Nodes(); len(got) != 1 || got[0] != "n1" {
		t.Errorf("Nodes = %v, want [n1]", got)
	}
	if gaps := cov.Gaps(t0, t0.Add(10*time.Minute)); len(gaps) != 0 {
		t.Errorf("gaps = %+v, want none: n1 is live and its agent Ready", gaps)
	}
}

// testVVM is a VPCVirtualMachine that made VM name in ns, with net1 on the
// LocalNet CUDN localnet-a. ip is its status address ("" for none); static
// is the spec's static address ("" for none).
func testVVM(ns, name, ip, static string) *unstructured.Unstructured {
	net := map[string]any{"name": "net1", "cudnRef": "localnet-a"}
	if static != "" {
		net["ipConfig"] = map[string]any{"mode": "static", "address": static}
	}
	st := map[string]any{"virtualMachineName": name}
	if ip != "" {
		st["networks"] = []any{map[string]any{"name": "net1", "ip": ip}}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
		"kind":       "VPCVirtualMachine",
		"metadata":   map[string]any{"namespace": ns, "name": name},
		"spec":       map[string]any{"networks": []any{net}},
		"status":     st,
	}}
}

// noGuestAgent is testVMI with no guest agent: the secondary interfaces
// report no address (and net2 is missing from status altogether).
func noGuestAgent(ns, name, node string) *unstructured.Unstructured {
	u := testVMI(ns, name, node)
	_ = unstructured.SetNestedSlice(u.Object, []any{
		map[string]any{"name": "default", "ipAddress": "10.128.0.5", "ipAddresses": []any{"10.128.0.5"}},
		map[string]any{"name": "net1"},
	}, "status", "interfaces")
	return u
}

func holder(t *testing.T, w *testWorld, a string) []flow.Holder {
	t.Helper()
	return w.index.Lookup(netip.MustParseAddr(a), t0)
}

// Ruling 22: a VM whose guest reports no address is named from its
// VPCVirtualMachine's status address.
func TestInformers_VVMStatusAddressNamesVM(t *testing.T) {
	w := startTestInformers(t,
		[]runtime.Object{testNode("n1", "10.240.0.21"), agentPod("agent-a", "n1", true, t0)},
		noGuestAgent("vms", "tf-b", "n1"), testVVM("vms", "tf-b", "10.250.3.11", ""))
	h := holder(t, w, "10.250.3.11")
	if len(h) != 1 || h[0].Ref != (flow.VMRef{Namespace: "vms", Name: "tf-b", Network: "vms/localnet-a", VVM: true}) || h[0].Node != "n1" {
		t.Errorf("10.250.3.11 = %+v, want vms/tf-b on vms/localnet-a (a vvm), n1", h)
	}
	// net2 has no address from any source.
	if got := w.vmis.unknownFor("vms", "tf-b"); len(got) != 1 || got[0] != "other/l2" {
		t.Errorf("unknown-address networks = %v, want [other/l2]", got)
	}
}

// The static address in the vvm spec is used when its status has none, and
// a vvm that arrives after its VM instance still names it.
func TestInformers_VVMStaticAddressAndLateVVM(t *testing.T) {
	w := startTestInformers(t,
		[]runtime.Object{testNode("n1", "10.240.0.21"), agentPod("agent-a", "n1", true, t0)},
		noGuestAgent("vms", "tf-b", "n1"))
	if got := w.vmis.unknownFor("vms", "tf-b"); len(got) != 2 {
		t.Errorf("before the vvm: unknown-address networks = %v, want both", got)
	}
	vvm := testVVM("vms", "tf-b", "", "10.250.3.40/24")
	if _, err := w.dyn.Resource(vvmGVR).Namespace("vms").Create(context.Background(), vvm, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the late vvm to name the VM", func() bool { return len(holder(t, w, "10.250.3.40")) == 1 })
	if h := holder(t, w, "10.250.3.40"); !h[0].Ref.VVM || h[0].Ref.Network != "vms/localnet-a" {
		t.Errorf("holder = %+v, want the vvm's VM on vms/localnet-a", h)
	}
	if got := w.vmis.unknownFor("vms", "tf-b"); len(got) != 1 || got[0] != "other/l2" {
		t.Errorf("after the vvm: unknown-address networks = %v, want [other/l2]", got)
	}
	if err := w.dyn.Resource(vvmGVR).Namespace("vms").Delete(context.Background(), "tf-b", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the vvm's address to go with it", func() bool { return len(w.vmis.unknownFor("vms", "tf-b")) == 2 })
}

// The guest's own report still counts, and a VM with every address known
// has no unknown networks.
func TestInformers_GuestAddressesNeedNoVVM(t *testing.T) {
	w := startTestInformers(t,
		[]runtime.Object{testNode("n1", "10.240.0.21"), agentPod("agent-a", "n1", true, t0)},
		testVMI("vms", "tf-b", "n1"))
	if got := w.vmis.unknownFor("vms", "tf-b"); len(got) != 0 {
		t.Errorf("unknown-address networks = %v, want none", got)
	}
	if h := holder(t, w, "10.250.3.11"); len(h) != 1 || h[0].Ref.VVM {
		t.Errorf("holder = %+v, want one, not a vvm", h)
	}
}
