package handler

import (
	"context"
	"fmt"
	"net/http"
	"sort"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
)

// maxFirewallPreviewBody caps the preview request body.
const maxFirewallPreviewBody = 1 << 20

var (
	firewallPolicyGVR = schema.GroupVersionResource{
		Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Resource: "firewallpolicies",
	}
	workloadGroupGVR = schema.GroupVersionResource{
		Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Resource: "workloadgroups",
	}
	firewallPodGVR = schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	// firewallNamespaceGVR: a namespace's labels say which primary network it is on.
	firewallNamespaceGVR = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
	// ipamClaimGVR: OVN-Kubernetes records a VM's persistent primary UDN address here.
	ipamClaimGVR = schema.GroupVersionResource{Group: "k8s.cni.cncf.io", Version: "v1alpha1", Resource: "ipamclaims"}
)

// FirewallHandler serves the distributed firewall views. It only reads: the
// preview endpoint works out what saving would do and writes nothing.
type FirewallHandler struct {
	dynClient dynamic.Interface
	clusterID string
	// own is the BFF's own account, used for a tenant user's reads and writes of
	// groups and policies (see WithTenantWrites). writes says whether tenant
	// writes are switched on.
	own    dynamic.Interface
	writes bool
}

// NewFirewallHandler creates a new handler.
func NewFirewallHandler(dynClient dynamic.Interface, clusterID string) *FirewallHandler {
	return &FirewallHandler{dynClient: dynClient, clusterID: clusterID}
}

// GatewayRuleRow is one rule of a VPCNetworkGateway's own firewall.
type GatewayRuleRow struct {
	Gateway     string `json:"gateway"`
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	Action      string `json:"action"`
	Direction   string `json:"direction"`
	Source      string `json:"source,omitempty"`
	Destination string `json:"destination,omitempty"`
	Protocol    string `json:"protocol"`
	Port        *int32 `json:"port,omitempty"`
	// Enabled is the gateway's spec.firewall.enabled; a disabled firewall's
	// rules are not applied.
	Enabled bool `json:"enabled"`
	// Priority is the rule's priority. The router pod applies a gateway's
	// rules lowest priority first, spec order for a tie.
	Priority int32 `json:"priority"`
	// Phase is the gateway's status.phase. The rules run only while it is Ready.
	Phase string `json:"phase"`
}

// FirewallProblem names a policy that is invalid or in conflict, and why.
type FirewallProblem struct {
	Policy string `json:"policy"`
	Reason string `json:"reason"`
}

// firewallState is everything the views are worked out from.
type firewallState struct {
	groups   []v1alpha1.WorkloadGroup
	policies []v1alpha1.FirewallPolicy
	// workloads are the VPCVirtualMachines and the plain KubeVirt VMs, each
	// with its ports, as the operator sees them.
	workloads []firewall.Workload
	// pods are the VMs' virt-launcher pods.
	pods []corev1.Pod
}

func (h *FirewallHandler) ready(w http.ResponseWriter, r *http.Request, method string) bool {
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return false
	}
	if r.Method != method {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return false
	}
	return true
}

// listAs lists a resource across all namespaces and converts each item to T.
func listAs[T any](ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource) ([]T, error) {
	list, err := dyn.Resource(gvr).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make([]T, 0, len(list.Items))
	for _, item := range list.Items {
		var t T
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(item.Object, &t); err != nil {
			return nil, fmt.Errorf("%s %q: %w", gvr.Resource, item.GetName(), err)
		}
		out = append(out, t)
	}
	return out, nil
}

func (h *FirewallHandler) load(ctx context.Context) (firewallState, error) {
	var s firewallState
	var err error
	if s.groups, err = listAs[v1alpha1.WorkloadGroup](ctx, h.dynClient, workloadGroupGVR); err != nil {
		return s, err
	}
	if s.policies, err = listAs[v1alpha1.FirewallPolicy](ctx, h.dynClient, firewallPolicyGVR); err != nil {
		return s, err
	}
	vvms, err := listAs[v1alpha1.VPCVirtualMachine](ctx, h.dynClient, vpcvmGVR)
	if err != nil {
		return s, err
	}
	vms, err := h.listOptional(ctx, kubevirtVMGVR, metav1.ListOptions{})
	if err != nil {
		return s, err
	}
	vmis, err := h.listOptional(ctx, kubevirtVMIGVR, metav1.ListOptions{})
	if err != nil {
		return s, err
	}
	podList, err := h.listOptional(ctx, firewallPodGVR, metav1.ListOptions{LabelSelector: "kubevirt.io=virt-launcher"})
	if err != nil {
		return s, err
	}
	pods := make([]corev1.Pod, 0, len(podList))
	for i := range podList {
		var pod corev1.Pod
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(podList[i].Object, &pod); err != nil {
			return s, fmt.Errorf("pod %q: %w", podList[i].GetName(), err)
		}
		pods = append(pods, pod)
	}
	primary, claims, err := h.primaryInputs(ctx)
	if err != nil {
		return s, err
	}
	s.workloads = firewall.Workloads(vvms, vms, vmis, pods, primary, claims)
	s.pods = pods
	return s, nil
}

// primaryInputs reads what decides each namespace's primary network
// (Namespaces, UDNs, CUDNs) and the VMs' IPAMClaims, as the operator does.
func (h *FirewallHandler) primaryInputs(ctx context.Context) (map[string]firewall.PrimaryNetwork, []unstructured.Unstructured, error) {
	var lists [4][]unstructured.Unstructured
	for i, gvr := range []schema.GroupVersionResource{firewallNamespaceGVR, udnGVR, cudnGVR, ipamClaimGVR} {
		items, err := h.listOptional(ctx, gvr, metav1.ListOptions{})
		if err != nil {
			return nil, nil, err
		}
		lists[i] = items
	}
	return firewall.PrimaryNetworks(lists[0], lists[1], lists[2]), lists[3], nil
}

// listOptional lists a resource whose kind the cluster may not serve (KubeVirt
// is not always installed). A missing kind gives an empty list.
func (h *FirewallHandler) listOptional(ctx context.Context, gvr schema.GroupVersionResource, opts metav1.ListOptions) ([]unstructured.Unstructured, error) {
	list, err := h.dynClient.Resource(gvr).List(ctx, opts)
	if err != nil {
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("%s: %w", gvr.Resource, err)
	}
	return list.Items, nil
}

// networkKinds reads the kind of every network from the CUDNs and UDNs, as the
// operator does. A kind the cluster does not serve adds nothing.
func (h *FirewallHandler) networkKinds(ctx context.Context) (firewall.NetworkKinds, error) {
	kinds := firewall.NetworkKinds{}
	// The cluster-wide kind comes last, so a CUDN decides when names clash.
	for _, gvr := range []schema.GroupVersionResource{udnGVR, cudnGVR} {
		list, err := h.dynClient.Resource(gvr).List(ctx, metav1.ListOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return nil, fmt.Errorf("%s: %w", gvr.Resource, err)
		}
		for i := range list.Items {
			kinds[list.Items[i].GetName()] = firewall.KindOfTopology(network.TopologyOf(&list.Items[i]))
		}
	}
	return kinds, nil
}

func (h *FirewallHandler) loadFailed(w http.ResponseWriter, r *http.Request, err error) {
	writeK8sFailure(w, r, err, "failed to load firewall state", "LIST_FAILED")
}

// HandleRules handles GET /api/v1/firewall/rules.
func (h *FirewallHandler) HandleRules(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r, http.MethodGet) {
		return
	}
	if tenantUser(r.Context()) {
		h.tenantRules(w, r)
		return
	}
	s, err := h.load(r.Context())
	if err != nil {
		h.loadFailed(w, r, err)
		return
	}
	gateways, err := listAs[v1alpha1.VPCNetworkGateway](r.Context(), h.dynClient, vpcNetworkGatewayGVR)
	if err != nil {
		h.loadFailed(w, r, err)
		return
	}
	plan := firewall.NewPlan(s.groups, s.policies, s.workloads)
	WriteJSON(w, http.StatusOK, map[string]interface{}{
		"rows":     withKinds(firewall.Rows(plan, s.policies), objectKindsByRule(plan, s.workloads)),
		"gateway":  gatewayRuleRows(gateways),
		"problems": planProblems(plan),
	})
}

// ruleRowWithKinds is a rule row plus the kind of each object that enforces it.
type ruleRowWithKinds struct {
	firewall.RuleRow
	// ObjectKinds maps a generated object's name to NetworkPolicy (primary
	// network) or MultiNetworkPolicy (secondary network).
	ObjectKinds map[string]string `json:"objectKinds,omitempty"`
}

// objectKindsByRule names, for each "policy/rule", the kind of every object the
// operator would write for it.
func objectKindsByRule(plan firewall.Plan, workloads []firewall.Workload) map[string]map[string]string {
	kindsByRule := map[string]map[string]string{}
	for _, d := range firewall.Compile(plan.Valid, plan.Resolved, workloads) {
		for _, id := range d.Rules {
			if kindsByRule[id] == nil {
				kindsByRule[id] = map[string]string{}
			}
			kindsByRule[id][d.Object.GetName()] = d.Object.GetKind()
		}
	}
	return kindsByRule
}

func withKinds(rows []firewall.RuleRow, kinds map[string]map[string]string) []ruleRowWithKinds {
	out := make([]ruleRowWithKinds, 0, len(rows))
	for _, r := range rows {
		out = append(out, ruleRowWithKinds{RuleRow: r, ObjectKinds: kinds[r.Policy+"/"+r.Rule]})
	}
	return out
}

func gatewayRuleRows(gateways []v1alpha1.VPCNetworkGateway) []GatewayRuleRow {
	rows := []GatewayRuleRow{}
	for _, g := range gateways {
		if g.Spec.Firewall == nil {
			continue
		}
		for _, r := range g.Spec.Firewall.OrderedRules() {
			rows = append(rows, GatewayRuleRow{
				Gateway: g.Name, Namespace: g.Namespace, Name: r.Name, Action: r.Action,
				Direction: r.Direction, Source: r.Source, Destination: r.Destination,
				Protocol: r.Protocol, Port: r.Port,
				Enabled: g.Spec.Firewall.Enabled, Priority: r.Priority, Phase: g.Status.Phase,
			})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Namespace != rows[j].Namespace {
			return rows[i].Namespace < rows[j].Namespace
		}
		return rows[i].Gateway < rows[j].Gateway
	})
	return rows
}

// planProblems lists the faulty policies, sorted by name.
func planProblems(plan firewall.Plan) []FirewallProblem {
	out := []FirewallProblem{}
	for name, reason := range plan.Conflicts {
		out = append(out, FirewallProblem{Policy: name, Reason: reason})
	}
	for name, err := range plan.Invalid {
		out = append(out, FirewallProblem{Policy: name, Reason: err.Error()})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Policy < out[j].Policy })
	return out
}

// HandleGroups handles GET /api/v1/firewall/groups. Each group carries its
// status.members as the operator wrote it.
func (h *FirewallHandler) HandleGroups(w http.ResponseWriter, r *http.Request) {
	if tenantUser(r.Context()) {
		h.serveObject(w, r, kindGroup, "")
		return
	}
	if !h.ready(w, r, http.MethodGet) {
		return
	}
	list, err := h.dynClient.Resource(workloadGroupGVR).List(r.Context(), metav1.ListOptions{})
	if err != nil {
		h.loadFailed(w, r, err)
		return
	}
	items := list.Items
	if items == nil {
		items = []unstructured.Unstructured{}
	}
	WriteJSON(w, http.StatusOK, items)
}

// HandleEffective handles GET /api/v1/firewall/effective?namespace=&vm=.
func (h *FirewallHandler) HandleEffective(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r, http.MethodGet) {
		return
	}
	ns, vm := r.URL.Query().Get("namespace"), r.URL.Query().Get("vm")
	if ns == "" || vm == "" {
		WriteError(w, http.StatusBadRequest, "namespace and vm are required", "MISSING_PARAMS")
		return
	}
	s, err := h.load(r.Context())
	if err != nil {
		h.loadFailed(w, r, err)
		return
	}
	plan := firewall.NewPlan(s.groups, s.policies, s.workloads)
	e := firewall.EffectiveFor(plan, s.policies, ns, vm)
	kinds := objectKindsByRule(plan, s.workloads)
	WriteJSON(w, http.StatusOK, map[string]interface{}{
		"groups": e.Groups, "in": withKinds(e.In, kinds), "out": withKinds(e.Out, kinds),
	})
}

// HandlePreview handles POST /api/v1/firewall/preview with {policy} or {group}.
func (h *FirewallHandler) HandlePreview(w http.ResponseWriter, r *http.Request) {
	if !h.ready(w, r, http.MethodPost) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFirewallPreviewBody)
	var body struct {
		Policy map[string]interface{} `json:"policy"`
		Group  map[string]interface{} `json:"group"`
	}
	if err := ReadJSON(r, &body); err != nil {
		writeBadBody(w, err)
		return
	}
	if (body.Policy == nil) == (body.Group == nil) {
		WriteError(w, http.StatusBadRequest, "send exactly one of policy or group", "INVALID_REQUEST")
		return
	}
	s, err := h.load(r.Context())
	if err != nil {
		h.loadFailed(w, r, err)
		return
	}
	if body.Policy != nil {
		var cand v1alpha1.FirewallPolicy
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(body.Policy, &cand); err != nil {
			WriteError(w, http.StatusBadRequest, "invalid policy", "INVALID_REQUEST")
			return
		}
		kinds, err := h.networkKinds(r.Context())
		if err != nil {
			h.loadFailed(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, firewall.PreviewPolicy(h.clusterID, s.groups, s.policies, s.workloads, cand, kinds))
		return
	}
	var cand v1alpha1.WorkloadGroup
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(body.Group, &cand); err != nil {
		WriteError(w, http.StatusBadRequest, "invalid group", "INVALID_REQUEST")
		return
	}
	members := firewall.PreviewGroup(cand, s.workloads)
	if members == nil {
		members = []v1alpha1.GroupMember{}
	}
	WriteJSON(w, http.StatusOK, map[string]interface{}{"members": members})
}

func (h *FirewallHandler) platformRead(w http.ResponseWriter, r *http.Request, k fwKind, name string) {
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}
	if name != "" {
		o, err := h.dynClient.Resource(k.gvr).Get(r.Context(), name, metav1.GetOptions{})
		if err != nil {
			writeK8sFailure(w, r, err, "failed to read "+k.kind, "GET_FAILED")
			return
		}
		WriteJSON(w, http.StatusOK, o.Object)
		return
	}
	list, err := h.dynClient.Resource(k.gvr).List(r.Context(), metav1.ListOptions{})
	if err != nil {
		h.loadFailed(w, r, err)
		return
	}
	items := list.Items
	if items == nil {
		items = []unstructured.Unstructured{}
	}
	WriteJSON(w, http.StatusOK, items)
}
