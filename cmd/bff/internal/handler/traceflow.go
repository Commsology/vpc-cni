package handler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/traceflow"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/transitgateway"
)

var (
	networkPolicyGVR       = schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"}
	multiNetworkPolicyGVR  = schema.GroupVersionResource{Group: "k8s.cni.cncf.io", Version: "v1beta1", Resource: "multi-networkpolicies"}
	adminNetworkPolicyGVR  = schema.GroupVersionResource{Group: "policy.networking.k8s.io", Version: "v1alpha1", Resource: "adminnetworkpolicies"}
	baselineAdminPolicyGVR = schema.GroupVersionResource{Group: "policy.networking.k8s.io", Version: "v1alpha1", Resource: "baselineadminnetworkpolicies"}
)

// TraceflowHandler answers GET /api/v1/traceflow: whether a packet can go from
// a source to a target, worked out from the rules. It reads only.
type TraceflowHandler struct {
	dyn dynamic.Interface
	vpc *VPCSnapshotCache
	fw  *FirewallHandler
	// transit reads the Transit Gateway for a target outside the VPC; nil =
	// the hop keeps its "not checked beyond" text.
	transit *TransitSource
}

// WithTransit lets a trace read the Transit Gateways this VPC is linked to.
func (h *TraceflowHandler) WithTransit(tgw transitgateway.Client) *TraceflowHandler {
	h.transit = NewTransitSource(tgw, h.transitSites)
	return h
}

// WithTransitPrefixes lets a trace add the address prefixes of the VPCs on a
// Transit Gateway to what the route report lists. It needs WithTransit first.
func (h *TraceflowHandler) WithTransitPrefixes(f func(ctx context.Context, vpcID string) ([]string, error)) *TraceflowHandler {
	if h.transit != nil {
		h.transit.WithPrefixes(f)
	}
	return h
}

// transitSites lists the Transit Gateway links the VPCSites name.
func (h *TraceflowHandler) transitSites(ctx context.Context) ([]TransitSite, error) {
	sites, err := listAs[v1alpha1.VPCSite](ctx, h.dyn, vpcSiteGVR)
	if err != nil {
		return nil, err
	}
	var out []TransitSite
	for _, s := range sites {
		if l := s.Spec.Link; l != nil {
			out = append(out, TransitSite{GatewayID: l.TransitGatewayID, OwnConn: l.ConnectionID, PeerConn: l.PeerConnectionID})
		}
	}
	return out, nil
}

// NewTraceflowHandler returns the handler; it shares the Topology page's VPC snapshot.
func NewTraceflowHandler(dyn dynamic.Interface, vpcSnapshots *VPCSnapshotCache) *TraceflowHandler {
	return &TraceflowHandler{dyn: dyn, vpc: vpcSnapshots, fw: NewFirewallHandler(dyn, "")}
}

type traceEnd struct {
	vm   *traceflow.VMRef
	addr string
}

type traceQuery struct {
	src, dst traceEnd
	packet   traceflow.Packet
}

var errBadTrace = errors.New("invalid trace")

func badTrace(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errBadTrace, fmt.Sprintf(format, args...))
}

// parseTraceQuery reads src, dst (each "ns/vm", "ns/vm/interface" or one
// address), proto, port and srcPort.
func parseTraceQuery(v url.Values) (traceQuery, error) {
	var q traceQuery
	var err error
	if q.src, err = parseTraceEnd("src", v.Get("src")); err != nil {
		return q, err
	}
	if q.dst, err = parseTraceEnd("dst", v.Get("dst")); err != nil {
		return q, err
	}
	q.packet.Proto = v.Get("proto")
	switch q.packet.Proto {
	case "tcp", "udp":
		if q.packet.DstPort, err = parsePort("port", v.Get("port")); err != nil {
			return q, err
		}
	case "icmp":
	default:
		return q, badTrace("proto must be tcp, udp or icmp")
	}
	if s := v.Get("srcPort"); s != "" {
		if q.packet.SrcPort, err = parsePort("srcPort", s); err != nil {
			return q, err
		}
	}
	return q, nil
}

func parseTraceEnd(name, s string) (traceEnd, error) {
	switch parts := strings.Split(s, "/"); {
	case s == "":
		return traceEnd{}, badTrace("%s is required", name)
	case len(parts) == 1:
		if _, err := netip.ParseAddr(s); err != nil {
			return traceEnd{}, badTrace("%s must be one address or ns/vm[/interface]", name)
		}
		return traceEnd{addr: s}, nil
	case len(parts) == 2 && isPrefixLen(parts[1]):
		return traceEnd{}, badTrace("%s must be one address, not a range", name)
	case len(parts) == 2:
		return traceEnd{vm: &traceflow.VMRef{Namespace: parts[0], Name: parts[1]}}, nil
	case len(parts) == 3:
		return traceEnd{vm: &traceflow.VMRef{Namespace: parts[0], Name: parts[1], Interface: parts[2]}}, nil
	}
	return traceEnd{}, badTrace("%s must be one address or ns/vm[/interface]", name)
}

func isPrefixLen(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= 0 && n <= 32
}

func parsePort(name, s string) (int32, error) {
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0, badTrace("%s must be a port from 1 to 65535", name)
	}
	return int32(n), nil
}

// Get handles GET /api/v1/traceflow.
func (h *TraceflowHandler) Get(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
		return
	}
	res, failure := h.run(r.Context(), r.URL.Query())
	if failure != nil {
		if failure.k8s {
			writeK8sFailure(w, r, failure.err, "failed to read the cluster", "TRACE_FAILED")
			return
		}
		WriteError(w, failure.status, failure.msg, failure.code)
		return
	}
	WriteJSON(w, http.StatusOK, res)
}

// Evaluate runs a trace for a caller that is not an HTTP request (the
// scheduled-trace runner). The query takes the same fields as the endpoint.
func (h *TraceflowHandler) Evaluate(ctx context.Context, v url.Values) (traceflow.Result, error) {
	res, failure := h.run(ctx, v)
	if failure != nil {
		return res, failure
	}
	return res, nil
}

// traceFailure is why a trace did not run: the status and code the endpoint
// answers with, and the error behind it.
type traceFailure struct {
	status int
	code   string
	msg    string
	k8s    bool
	err    error
}

func (f *traceFailure) Error() string { return f.msg }
func (f *traceFailure) Unwrap() error { return f.err }

func (h *TraceflowHandler) run(ctx context.Context, v url.Values) (traceflow.Result, *traceFailure) {
	res, _, failure := h.trace(ctx, v)
	return res, failure
}

// trace runs a trace and also returns the inputs it read, for a caller (the
// real-packet probe) that needs to know which ends and gateway were judged.
func (h *TraceflowHandler) trace(ctx context.Context, v url.Values) (traceflow.Result, traceflow.Inputs, *traceFailure) {
	q, err := parseTraceQuery(v)
	if err != nil {
		return traceflow.Result{}, traceflow.Inputs{}, &traceFailure{status: http.StatusBadRequest, code: "INVALID_TRACE", msg: err.Error(), err: err}
	}
	snap, err := h.vpc.Get(ctx, false)
	if err != nil {
		if errors.Is(err, ErrVPCPending) {
			return traceflow.Result{}, traceflow.Inputs{}, &traceFailure{status: http.StatusServiceUnavailable, code: "VPC_PENDING", msg: "VPC data is still loading", err: err}
		}
		slog.ErrorContext(ctx, "trace: VPC snapshot failed", "error", err)
		return traceflow.Result{}, traceflow.Inputs{}, &traceFailure{status: http.StatusServiceUnavailable, code: "VPC_UNAVAILABLE", msg: "VPC data is not available", err: err}
	}
	in, status, err := h.inputs(ctx, q, snap)
	if err != nil {
		if status == http.StatusInternalServerError {
			return traceflow.Result{}, in, &traceFailure{status: status, code: "TRACE_FAILED", msg: "failed to read the cluster", k8s: true, err: err}
		}
		code := "INVALID_TRACE"
		if status == http.StatusNotFound {
			code = "NOT_FOUND"
		}
		return traceflow.Result{}, in, &traceFailure{status: status, code: code, msg: err.Error(), err: err}
	}
	return traceflow.Trace(in), in, nil
}

// inputs gathers everything a trace reads. The status is 400 or 404 for a
// problem with the query, 500 for a failed read.
func (h *TraceflowHandler) inputs(ctx context.Context, q traceQuery, snap *VPCSnapshot) (traceflow.Inputs, int, error) {
	in := traceflow.Inputs{Packet: q.packet, VPC: vpcView(snap)}
	cluster, err := ReadClusterSnapshot(ctx, h.dyn)
	if err != nil {
		return in, http.StatusInternalServerError, err
	}
	fw, err := h.fw.load(ctx)
	if err != nil {
		return in, http.StatusInternalServerError, err
	}
	if h.transit != nil && q.dst.vm == nil {
		in.Transit, in.TransitNote = h.transit.Read(ctx)
	}
	in.Plan = firewall.NewPlan(fw.groups, fw.policies, fw.workloads)
	nsLabels, err := h.namespaceLabels(ctx)
	if err != nil {
		return in, http.StatusInternalServerError, err
	}
	if in.Policies, err = h.policies(ctx); err != nil {
		return in, http.StatusInternalServerError, err
	}
	in.AdminCount = h.adminCounter(ctx, nsLabels)
	in.Admin, in.AdminUnreadable = h.adminPolicies(ctx)
	gws, err := listAs[v1alpha1.VPCNetworkGateway](ctx, h.dyn, vpcNetworkGatewayGVR)
	if err != nil {
		return in, http.StatusInternalServerError, err
	}
	in.Gateways = map[string]*v1alpha1.VPCNetworkGateway{}
	for i := range gws {
		in.Gateways[gws[i].Namespace+"/"+gws[i].Name] = &gws[i]
	}
	vpns, err := listAs[v1alpha1.VPCSiteVPN](ctx, h.dyn, vpcSiteVPNGVR)
	if err != nil {
		// The trace still runs; hops that need the site VPNs say "not checked".
		slog.WarnContext(ctx, "trace: site VPNs could not be read", "error", err)
		in.SiteVPNsUnreadable = true
	}
	for i := range vpns {
		in.SiteVPNs = append(in.SiteVPNs, &vpns[i])
	}
	in.Known = knownEnds(cluster, snap, fw.workloads, fw.pods, nsLabels)
	if in.Src, err = pickEnd(q.src, q.dst, in.Known); err != nil {
		return in, statusOf(err), err
	}
	if in.Dst, err = pickEnd(q.dst, q.src, in.Known); err != nil {
		return in, statusOf(err), err
	}
	return in, 0, nil
}

var errNoVM = errors.New("no such VM")

func statusOf(err error) int {
	if errors.Is(err, errNoVM) {
		return http.StatusNotFound
	}
	return http.StatusBadRequest
}

// pickEnd turns a query end into a trace end. A VM with several interfaces
// needs the interface named, unless only one shares a network with the other
// end.
func pickEnd(e, other traceEnd, known []traceflow.End) (traceflow.End, error) {
	if e.vm == nil {
		return traceflow.End{Address: e.addr}, nil
	}
	var mine []traceflow.End
	for _, k := range known {
		if k.VM.Namespace == e.vm.Namespace && k.VM.Name == e.vm.Name {
			mine = append(mine, k)
		}
	}
	if len(mine) == 0 {
		return traceflow.End{}, fmt.Errorf("%w: VM %s/%s", errNoVM, e.vm.Namespace, e.vm.Name)
	}
	if e.vm.Interface != "" {
		for _, k := range mine {
			if k.VM.Interface == e.vm.Interface {
				return k, nil
			}
		}
		return traceflow.End{}, fmt.Errorf("%w: VM %s/%s has no interface %s", errNoVM, e.vm.Namespace, e.vm.Name, e.vm.Interface)
	}
	if len(mine) == 1 {
		return mine[0], nil
	}
	if other.vm != nil {
		var shared []traceflow.End
		for _, k := range mine {
			for _, o := range known {
				if o.VM.Namespace == other.vm.Namespace && o.VM.Name == other.vm.Name && o.Network == k.Network {
					shared = append(shared, k)
					break
				}
			}
		}
		if len(shared) == 1 {
			return shared[0], nil
		}
	}
	names := make([]string, 0, len(mine))
	for _, k := range mine {
		names = append(names, k.VM.Interface)
	}
	return traceflow.End{}, badTrace("VM %s/%s has several interfaces; name one of %s", e.vm.Namespace, e.vm.Name, strings.Join(names, ", "))
}

// knownEnds lists every VM interface as a trace end. A VM's labels are its
// running virt-launcher pod's, which is what policies select; with no such
// pod they are unknown (nil).
func knownEnds(cluster *ClusterSnapshot, snap *VPCSnapshot, workloads []firewall.Workload, pods []corev1.Pod, nsLabels map[string]map[string]string) []traceflow.End {
	wl := map[string]firewall.Workload{}
	for _, w := range workloads {
		wl[w.Namespace+"/"+w.VMName] = w
	}
	podLabels := map[string]map[string]string{}
	for _, p := range pods {
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		if vm := p.Labels["vm.kubevirt.io/name"]; vm != "" {
			podLabels[p.Namespace+"/"+vm] = p.Labels
		}
	}
	gwFor := map[string]string{}
	for _, g := range cluster.Gateways {
		for _, k := range g.NetworkKeys {
			gwFor[k] = g.Namespace + "/" + g.Name
		}
	}
	var out []traceflow.End
	for _, vm := range cluster.VMs {
		w := wl[vm.Namespace+"/"+vm.Name]
		for _, iface := range vm.Interfaces {
			e := traceflow.End{
				VM:      &traceflow.VMRef{Namespace: vm.Namespace, Name: vm.Name, Interface: iface.Name},
				Address: iface.IP, Node: vm.Node, Labels: podLabels[vm.Namespace+"/"+vm.Name], NamespaceLabels: nsLabels[vm.Namespace],
			}
			if iface.Pod {
				e.Topology = "primary"
				out = append(out, e)
				continue
			}
			n := cluster.Networks[iface.NetworkKey]
			e.Network, e.FWNetwork, e.NetworkKey = iface.NADRef, n.Name, iface.NetworkKey
			for _, p := range w.Ports {
				if p.IP != "" && p.IP == iface.IP {
					e.FWNetwork = p.Network
				}
			}
			switch strings.ToLower(n.Topology) {
			case "localnet":
				e.Topology = "localnet"
				if v, ok := snap.VNIsByMAC[strings.ToLower(iface.MAC)]; ok {
					v := v
					e.VNI = &v
				}
			case "layer2":
				e.Topology, e.Gateway = "layer2", gwFor[iface.NetworkKey]
			}
			out = append(out, e)
		}
	}
	return out
}

func vpcView(s *VPCSnapshot) traceflow.VPCView {
	v := traceflow.VPCView{
		Subnets: s.Subnets, ACLs: s.ACLs, Tables: s.RoutingTables, Routes: s.Routes,
		FloatingIPs: s.FloatingIPs, VNIs: s.VNIsByID, FetchedAt: s.FetchedAt,
		Groups: make(map[string]traceflow.SecurityGroup, len(s.SGRules)),
	}
	for id, rules := range s.SGRules {
		v.Groups[id] = traceflow.SecurityGroup{ID: id, Name: s.SGNames[id], Rules: rules}
	}
	return v
}

func (h *TraceflowHandler) namespaceLabels(ctx context.Context) (map[string]map[string]string, error) {
	list, err := h.dyn.Resource(firewallNamespaceGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	out := make(map[string]map[string]string, len(list.Items))
	for _, ns := range list.Items {
		out[ns.GetName()] = ns.GetLabels()
	}
	return out, nil
}

// policies reads every NetworkPolicy and MultiNetworkPolicy. A cluster without
// the MultiNetworkPolicy kind has none.
func (h *TraceflowHandler) policies(ctx context.Context) ([]traceflow.Policy, error) {
	var out []traceflow.Policy
	for _, gvr := range []schema.GroupVersionResource{networkPolicyGVR, multiNetworkPolicyGVR} {
		list, err := h.dyn.Resource(gvr).List(ctx, metav1.ListOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for i := range list.Items {
			p, err := traceflow.PolicyFromUnstructured(&list.Items[i])
			if err != nil {
				// Kept, marked unreadable: the trace cannot say it allows.
				slog.WarnContext(ctx, "trace: a policy could not be read", "error", err)
			}
			out = append(out, p)
		}
	}
	return out, nil
}

// adminPolicies reads the admin and baseline admin network policies. The
// second result is true when any could not be listed or read, so nothing can
// be said about what the admin layer decides.
func (h *TraceflowHandler) adminPolicies(ctx context.Context) ([]traceflow.AdminPolicy, bool) {
	var out []traceflow.AdminPolicy
	unreadable := false
	for _, gvr := range []schema.GroupVersionResource{adminNetworkPolicyGVR, baselineAdminPolicyGVR} {
		list, err := h.dyn.Resource(gvr).List(ctx, metav1.ListOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			slog.WarnContext(ctx, "trace: admin network policies could not be read", "error", err)
			unreadable = true
			continue
		}
		for i := range list.Items {
			pol, err := traceflow.AdminPolicyFromUnstructured(&list.Items[i])
			if err != nil {
				slog.WarnContext(ctx, "trace: an admin network policy could not be read", "error", err)
				unreadable = true
				continue
			}
			out = append(out, pol)
		}
	}
	return out, unreadable
}

// adminCounter counts the admin network policies whose subject could select a
// VM and that have a rule that could match the packet. Their rules are not
// judged in this release. If they cannot be read, the count is not known, and
// every VM gets a not-checked hop.
func (h *TraceflowHandler) adminCounter(ctx context.Context, nsLabels map[string]map[string]string) func(string, map[string]string, string, string, traceflow.Packet) int {
	var specs []map[string]interface{}
	unknown := false
	for _, gvr := range []schema.GroupVersionResource{adminNetworkPolicyGVR, baselineAdminPolicyGVR} {
		list, err := h.dyn.Resource(gvr).List(ctx, metav1.ListOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			slog.WarnContext(ctx, "trace: admin network policies could not be read", "error", err)
			unknown = true
			continue
		}
		for _, item := range list.Items {
			spec, _, _ := unstructured.NestedMap(item.Object, "spec")
			specs = append(specs, spec)
		}
	}
	return func(ns string, podLabels map[string]string, dir, peer string, p traceflow.Packet) int {
		if unknown {
			return 1
		}
		n := 0
		for _, s := range specs {
			subj, _ := s["subject"].(map[string]interface{})
			if subjectSelects(subj, nsLabels[ns], podLabels) && adminRulesCouldMatch(s, dir, peer, p) {
				n++
			}
		}
		return n
	}
}

// adminRulesCouldMatch reports whether any rule of an admin policy on this
// side could match the packet and the peer. A peer named by a selector
// (namespaces, pods, nodes) counts as a possible match; only network CIDRs
// are checked against the address.
func adminRulesCouldMatch(spec map[string]interface{}, dir, peer string, p traceflow.Packet) bool {
	rulesKey, peersKey := "ingress", "from"
	if dir == "out" {
		rulesKey, peersKey = "egress", "to"
	}
	rules, _ := spec[rulesKey].([]interface{})
	for _, r := range rules {
		rule, _ := r.(map[string]interface{})
		if !adminPortsMatch(rule["ports"], p) {
			continue
		}
		peers, _ := rule[peersKey].([]interface{})
		if len(peers) == 0 {
			return true
		}
		for _, pr := range peers {
			m, _ := pr.(map[string]interface{})
			nets, ok := m["networks"].([]interface{})
			if !ok {
				return true
			}
			for _, c := range nets {
				if pfx, err := netip.ParsePrefix(fmt.Sprint(c)); err == nil {
					if a, err := netip.ParseAddr(peer); err == nil && pfx.Contains(a) {
						return true
					}
				}
			}
		}
	}
	return false
}

// adminPortsMatch: no ports means every packet; a port list never matches ICMP;
// a named port could match.
func adminPortsMatch(raw interface{}, p traceflow.Packet) bool {
	ports, _ := raw.([]interface{})
	if len(ports) == 0 {
		return true
	}
	if p.Proto == "icmp" {
		return false
	}
	for _, x := range ports {
		m, _ := x.(map[string]interface{})
		if num, ok := m["portNumber"].(map[string]interface{}); ok {
			if strings.EqualFold(fmt.Sprint(num["protocol"]), p.Proto) && toInt(num["port"]) == int64(p.DstPort) {
				return true
			}
			continue
		}
		if rng, ok := m["portRange"].(map[string]interface{}); ok {
			if strings.EqualFold(fmt.Sprint(rng["protocol"]), p.Proto) && int64(p.DstPort) >= toInt(rng["start"]) && int64(p.DstPort) <= toInt(rng["end"]) {
				return true
			}
			continue
		}
		if _, ok := m["namedPort"]; ok {
			return true
		}
	}
	return false
}

func toInt(v interface{}) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case float64:
		return int64(n)
	case int:
		return int64(n)
	}
	return -1
}

// subjectSelects reads an admin policy subject: {namespaces: selector} or
// {pods: {namespaceSelector, podSelector}}.
func subjectSelects(subj map[string]interface{}, nsLabels, podLabels map[string]string) bool {
	if sel, ok := subj["namespaces"].(map[string]interface{}); ok {
		return selectorMatches(sel, nsLabels)
	}
	if pods, ok := subj["pods"].(map[string]interface{}); ok {
		nsSel, _ := pods["namespaceSelector"].(map[string]interface{})
		podSel, _ := pods["podSelector"].(map[string]interface{})
		return selectorMatches(nsSel, nsLabels) && selectorMatches(podSel, podLabels)
	}
	return false
}

func selectorMatches(raw map[string]interface{}, l map[string]string) bool {
	var sel metav1.LabelSelector
	if raw != nil {
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &sel); err != nil {
			return true
		}
	}
	s, err := metav1.LabelSelectorAsSelector(&sel)
	return err != nil || s.Matches(labels.Set(l))
}
