package handler

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	authzv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/traceflow"
)

const (
	// probeMinGap and probeMaxPerHour are the spec's caps: an admin typing,
	// not a scan. They are per BFF process.
	probeMinGap     = 5 * time.Second
	probeMaxPerHour = 30
	// probeTimeout bounds one exec; the command itself gives up after 3 s.
	probeTimeout = 10 * time.Second
	// probeContainer is the router container of a gateway pod.
	probeContainer = "gateway"
	haRoleLabel    = "vpc.rovs.ibm.com/ha-role"
)

// PodExecutor runs one fixed command in a container and returns what it
// printed and its exit code. A non-nil error means the command could not be
// run or its result could not be read, not that it exited non-zero.
type PodExecutor interface {
	Exec(ctx context.Context, namespace, pod, container string, command []string) (stdout, stderr string, exitCode int, err error)
}

// ProbeHandler sends one real test packet along a traced path and puts the
// result next to the rules-based verdict. It is off unless the chart turns it
// on. The packet is sent from the router pod of the gateway the source sits
// behind, by running ping or nc there, never from a VM. Only a caller who holds
// create on vpcnetworking/traceprobe (the console admin role, when the feature
// is on) may send one; the BFF's own account does the exec.
type ProbeHandler struct {
	enabled bool
	k8s     kubernetes.Interface
	exec    PodExecutor
	// routerSA is the service account the operator runs router pods under (set
	// only when the operator manages the router SCC); empty = not checked.
	routerSA string
	trace    func(ctx context.Context, v url.Values) (traceflow.Result, traceflow.Inputs, *traceFailure)
	now      func() time.Time

	mu       sync.Mutex
	inflight bool
	sent     []time.Time
}

// NewProbeHandler returns the handler. trace is the rules-based trace.
func NewProbeHandler(enabled bool, k8s kubernetes.Interface, exec PodExecutor, trace func(ctx context.Context, v url.Values) (traceflow.Result, traceflow.Inputs, *traceFailure)) *ProbeHandler {
	return &ProbeHandler{enabled: enabled, k8s: k8s, exec: exec, trace: trace, now: time.Now}
}

// WithRouterServiceAccount makes the handler send only from a pod that runs
// under this service account, a second check beside the owner reference.
func (h *ProbeHandler) WithRouterServiceAccount(sa string) *ProbeHandler {
	h.routerSA = sa
	return h
}

// ProbeResponse is the answer: the rules-based trace and the measured probe.
type ProbeResponse struct {
	Trace traceflow.Result `json:"trace"`
	Probe traceflow.Probe  `json:"probe"`
}

// Serve handles GET /api/v1/traceflow/probe (is the feature on) and POST (send
// one packet; the query takes the same fields as GET /api/v1/traceflow).
func (h *ProbeHandler) Serve(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		WriteJSON(w, http.StatusOK, map[string]bool{"enabled": h.enabled && h.k8s != nil && h.exec != nil})
	case http.MethodPost:
		h.send(w, r)
	default:
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
	}
}

func (h *ProbeHandler) send(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !h.enabled || h.k8s == nil || h.exec == nil {
		WriteError(w, http.StatusServiceUnavailable, "the real test packet is not enabled", "TRACE_PROBE_DISABLED")
		return
	}
	user := auth.GetUserFromContext(ctx)
	if user == nil {
		WriteError(w, http.StatusUnauthorized, "unauthorized", "UNAUTHORIZED")
		return
	}
	res, err := h.k8s.AuthorizationV1().SubjectAccessReviews().Create(ctx, &authzv1.SubjectAccessReview{
		Spec: authzv1.SubjectAccessReviewSpec{
			User: user.Name, Groups: user.Groups, UID: user.UID, Extra: user.ReviewExtra(),
			ResourceAttributes: &authzv1.ResourceAttributes{
				Group: "vpc.rovs.ibm.com", Resource: "vpcnetworking", Subresource: "traceprobe", Verb: "create",
			},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		slog.ErrorContext(ctx, "trace probe access review failed", "error", err)
		WriteError(w, http.StatusServiceUnavailable, "cannot check access", "AUTHORIZATION_UNAVAILABLE")
		return
	}
	if !res.Status.Allowed {
		slog.WarnContext(ctx, "audit: traceflow probe refused", "audit", true, "user", user.Name)
		WriteError(w, http.StatusForbidden, "only administrators with the trace probe right can send a real test packet", "TRACE_PROBE_FORBIDDEN")
		return
	}

	result, in, failure := h.trace(ctx, r.URL.Query())
	if failure != nil {
		if failure.k8s {
			writeK8sFailure(w, r, failure.err, "failed to read the cluster", "TRACE_FAILED")
			return
		}
		WriteError(w, failure.status, failure.msg, failure.code)
		return
	}
	src, packet := traceflow.ProbeSource(in)
	probe := traceflow.Probe{Evidence: "measured", Agreement: traceflow.NotCompared, Note: traceflow.ProbeNote, At: h.now()}
	scope, ok := traceflow.ProbeScope(result.Hops)
	if !ok || src.Gateway == "" {
		probe.Explanation = "no router on this path: a real test packet is sent from a gateway's router pod, and this path does not start behind a gateway"
		h.audit(ctx, user.Name, r, packet, src.Gateway, "", "not-sent: "+probe.Explanation)
		WriteJSON(w, http.StatusOK, ProbeResponse{Trace: result, Probe: probe})
		return
	}
	cmd, err := traceflow.ProbeCommandFrom(packet, traceflow.ProbeFrom(in.Gateways[src.Gateway], packet.SrcIP, packet.DstIP))
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error(), "INVALID_PROBE")
		return
	}
	pod, why := h.routerPod(ctx, in.Gateways[src.Gateway], src.Gateway)
	if pod == nil {
		probe.Explanation = why
		h.audit(ctx, user.Name, r, packet, src.Gateway, "", "not-sent: "+why)
		WriteJSON(w, http.StatusOK, ProbeResponse{Trace: result, Probe: probe})
		return
	}
	if code, msg := h.reserve(); code != 0 {
		slog.WarnContext(ctx, "audit: traceflow probe rate limited", "audit", true, "user", user.Name, "reason", msg)
		w.Header().Set("Retry-After", "5")
		WriteError(w, code, msg, "TRACE_PROBE_RATE_LIMITED")
		return
	}
	defer h.release()

	// One exec, never retried: a lost connection leaves the answer unknown,
	// and the admin sends again (inside the same caps) if they still want it.
	execCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	stdout, stderr, exit, execErr := h.exec.Exec(execCtx, pod.Namespace, pod.Name, probeContainer, cmd)
	probe.Sent, probe.From, probe.Command, probe.At = true, pod.Name, strings.Join(cmd, " "), h.now()
	if execErr != nil {
		probe.Outcome, probe.Detail = traceflow.Failed, "the command could not be run in the router pod: "+execErr.Error()
	} else {
		probe.Outcome, probe.Detail = traceflow.ParseProbe(packet.Proto, exit, stdout, stderr)
	}
	probe.ScopeVerdict = traceflow.Conclude(scope).Verdict
	probe.Agreement, probe.Explanation = traceflow.Compare(probe.ScopeVerdict, probe.Outcome)
	h.audit(ctx, user.Name, r, packet, src.Gateway, pod.Name, fmt.Sprintf("%s (%s)", probe.Outcome, probe.Agreement))
	WriteJSON(w, http.StatusOK, ProbeResponse{Trace: result, Probe: probe})
}

func (h *ProbeHandler) audit(ctx context.Context, user string, r *http.Request, p traceflow.Packet, gateway, pod, outcome string) {
	slog.InfoContext(ctx, "audit: traceflow probe", "audit", true, "user", user,
		"src", r.URL.Query().Get("src"), "dst", r.URL.Query().Get("dst"), "proto", p.Proto, "port", p.DstPort,
		"gateway", gateway, "pod", pod, "outcome", outcome)
}

// reserve takes the right to send now: nothing in flight, 5 s since the last
// packet, fewer than 30 in the last hour. It returns a status and reason when
// it cannot.
func (h *ProbeHandler) reserve() (int, string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	if h.inflight {
		return http.StatusTooManyRequests, "a real test packet is already being sent"
	}
	kept := h.sent[:0]
	for _, t := range h.sent {
		if now.Sub(t) < time.Hour {
			kept = append(kept, t)
		}
	}
	h.sent = kept
	if n := len(h.sent); n > 0 && now.Sub(h.sent[n-1]) < probeMinGap {
		return http.StatusTooManyRequests, "one real test packet every 5 seconds at most"
	}
	if len(h.sent) >= probeMaxPerHour {
		return http.StatusTooManyRequests, fmt.Sprintf("%d real test packets an hour at most", probeMaxPerHour)
	}
	h.inflight = true
	h.sent = append(h.sent, now)
	return 0, ""
}

func (h *ProbeHandler) release() {
	h.mu.Lock()
	h.inflight = false
	h.mu.Unlock()
}

// routerPod finds the pod to send from: a running, ready pod that the gateway
// controls. Labels and names on a pod can be set by anyone who may create pods
// in the namespace, so the pod counts only if its controller reference names this
// gateway's kind, API version, name and UID (the operator makes the router pod
// with exactly that reference), and its name is one the operator gives router
// pods. With a high availability pair it is the active member; two ready pods
// with no role to tell them apart are not guessed between.
func (h *ProbeHandler) routerPod(ctx context.Context, gw *v1alpha1.VPCNetworkGateway, key string) (*corev1.Pod, string) {
	if gw == nil || gw.UID == "" {
		return nil, fmt.Sprintf("gateway %s was not read from the cluster, so its router pod is not chosen", key)
	}
	pods, err := h.k8s.CoreV1().Pods(gw.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "app=vng-" + gw.Name})
	if err != nil {
		slog.ErrorContext(ctx, "trace probe: listing router pods failed", "error", err)
		return nil, "the gateway's router pods could not be listed"
	}
	var ready []*corev1.Pod
	for i := range pods.Items {
		p := &pods.Items[i]
		if !(strings.HasPrefix(p.Name, "vng-") || strings.HasPrefix(p.Name, "vngb-")) || !routerOwnedBy(p, gw) || !routerReady(p) || (h.routerSA != "" && p.Spec.ServiceAccountName != h.routerSA) {
			continue
		}
		ready = append(ready, p)
	}
	switch len(ready) {
	case 0:
		return nil, fmt.Sprintf("gateway %s has no ready router pod to send from", key)
	case 1:
		return ready[0], ""
	}
	var active []*corev1.Pod
	for _, p := range ready {
		if p.Labels[haRoleLabel] == "active" {
			active = append(active, p)
		}
	}
	if len(active) == 1 {
		return active[0], ""
	}
	return nil, fmt.Sprintf("gateway %s has %d ready router pods and none is the single active one, so the sender is not chosen", key, len(ready))
}

// routerOwnedBy: the pod's controller is this gateway object (same UID).
func routerOwnedBy(p *corev1.Pod, gw *v1alpha1.VPCNetworkGateway) bool {
	o := metav1.GetControllerOfNoCopy(p)
	return o != nil && o.Kind == "VPCNetworkGateway" && o.APIVersion == v1alpha1.GroupVersion.String() &&
		o.Name == gw.Name && o.UID == gw.UID
}

func routerReady(p *corev1.Pod) bool {
	if p.Status.Phase != corev1.PodRunning || p.DeletionTimestamp != nil {
		return false
	}
	for _, c := range p.Status.ContainerStatuses {
		if c.Name == probeContainer {
			return c.Ready
		}
	}
	return false
}
