package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	authv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flowauth"
)

const (
	enrollAudience     = "flow-collector"
	agentComponentKey  = "app.kubernetes.io/component"
	agentComponentVal  = "flow-agent"
	extraNodeName      = "authentication.kubernetes.io/node-name"
	extraPodName       = "authentication.kubernetes.io/pod-name"
	extraPodUID        = "authentication.kubernetes.io/pod-uid"
	enrollMinInterval  = 5 * time.Second
	maxEnrollBodyBytes = 8 << 10
)

// Refusal reasons, counted and shown in the status. They are fixed words, so a
// caller learns nothing from them and the counters stay small.
const (
	reasonUnauthenticated     = "unauthenticated"
	reasonReviewError         = "reviewError"
	reasonWrongServiceAccount = "wrongServiceAccount"
	reasonPodMismatch         = "podMismatch"
	reasonRateLimited         = "rateLimited"
	reasonBadRequest          = "badRequest"
)

var enrollReasons = []string{
	reasonUnauthenticated, reasonReviewError, reasonWrongServiceAccount,
	reasonPodMismatch, reasonRateLimited, reasonBadRequest,
}

// tokenIdentity is what the cluster says about a service-account token.
type tokenIdentity struct {
	Authenticated bool
	Username      string
	Audiences     []string
	Extra         map[string][]string
}

// tokenReviewer asks the cluster who a token belongs to, for the given audiences.
type tokenReviewer interface {
	Review(ctx context.Context, token string, audiences []string) (tokenIdentity, error)
}

// podGetter reads one pod.
type podGetter interface {
	Get(ctx context.Context, namespace, name string) (*corev1.Pod, error)
}

// enrollStats are the enrollment counters.
type enrollStats struct {
	OK      uint64            `json:"ok"`
	Refused map[string]uint64 `json:"refused"`
}

// enroller signs a client certificate for an agent that proves, with a token
// the cluster vouches for, which pod it is in, if that pod is a flow-agent pod
// on the node the token names. The certificate's worker is the pod's node.
type enroller struct {
	ca             *flowauth.CA
	reviewer       tokenReviewer
	pods           podGetter
	namespace      string // the agents' namespace
	serviceAccount string // the agents' service account
	ttl            time.Duration
	now            func() time.Time // nil means time.Now

	ok      atomic.Uint64
	refused [6]atomic.Uint64 // indexed as enrollReasons

	mu   sync.Mutex
	last map[string]time.Time // node -> last verified request
}

func (e *enroller) clock() time.Time {
	if e.now != nil {
		return e.now()
	}
	return time.Now()
}

func (e *enroller) stats() enrollStats {
	s := enrollStats{OK: e.ok.Load(), Refused: map[string]uint64{}}
	for i, r := range enrollReasons {
		s.Refused[r] = e.refused[i].Load()
	}
	return s
}

func (e *enroller) refuse(w http.ResponseWriter, code int, reason, msg string) {
	for i, r := range enrollReasons {
		if r == reason {
			e.refused[i].Add(1)
		}
	}
	slog.Warn("enrollment refused", "reason", reason)
	http.Error(w, msg, code)
}

// allow lets one verified request per node through every enrollMinInterval.
func (e *enroller) allow(node string, now time.Time) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.last == nil {
		e.last = map[string]time.Time{}
	}
	if t, ok := e.last[node]; ok && now.Sub(t) < enrollMinInterval {
		return false
	}
	for n, t := range e.last {
		if now.Sub(t) >= enrollMinInterval {
			delete(e.last, n)
		}
	}
	e.last[node] = now
	return true
}

func (e *enroller) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	scheme, token, found := strings.Cut(r.Header.Get("Authorization"), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
		e.refuse(w, http.StatusUnauthorized, reasonUnauthenticated, "unauthorized")
		return
	}
	id, err := e.reviewer.Review(r.Context(), strings.TrimSpace(token), []string{enrollAudience})
	if err != nil {
		slog.Error("token review failed", "error", err)
		e.refuse(w, http.StatusServiceUnavailable, reasonReviewError, "try again later")
		return
	}
	if !id.Authenticated || !listHas(id.Audiences, enrollAudience) {
		e.refuse(w, http.StatusUnauthorized, reasonUnauthenticated, "unauthorized")
		return
	}
	node, podName, podUID := first(id.Extra[extraNodeName]), first(id.Extra[extraPodName]), first(id.Extra[extraPodUID])
	if id.Username != "system:serviceaccount:"+e.namespace+":"+e.serviceAccount || node == "" || podName == "" || podUID == "" {
		e.refuse(w, http.StatusForbidden, reasonWrongServiceAccount, "forbidden")
		return
	}
	pod, err := e.pods.Get(r.Context(), e.namespace, podName)
	if err != nil || pod == nil || pod.Labels[agentComponentKey] != agentComponentVal ||
		string(pod.UID) != podUID || pod.Spec.NodeName != node {
		e.refuse(w, http.StatusForbidden, reasonPodMismatch, "forbidden")
		return
	}
	now := e.clock()
	if !e.allow(node, now) {
		e.refuse(w, http.StatusTooManyRequests, reasonRateLimited, "too many requests")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxEnrollBodyBytes))
	if err != nil {
		e.refuse(w, http.StatusBadRequest, reasonBadRequest, "bad request")
		return
	}
	certPEM, notAfter, err := e.ca.SignCSR(body, node, e.ttl, now)
	if err != nil {
		e.refuse(w, http.StatusBadRequest, reasonBadRequest, "bad request")
		return
	}
	e.ok.Add(1)
	slog.Info("enrolled an agent", "node", node, "notAfter", notAfter.UTC().Format(time.RFC3339))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"cert":     string(certPEM),
		"ca":       string(e.ca.CertPEM()),
		"notAfter": notAfter.UTC().Format(time.RFC3339),
	})
}

func listHas(l []string, s string) bool {
	for _, v := range l {
		if v == s {
			return true
		}
	}
	return false
}

// first is the only value of a one-value list, or "" for any other length.
func first(l []string) string {
	if len(l) != 1 {
		return ""
	}
	return l[0]
}

// kubeReviewer is the tokenReviewer backed by the cluster's TokenReview API.
type kubeReviewer struct{ kube kubernetes.Interface }

func (k kubeReviewer) Review(ctx context.Context, token string, audiences []string) (tokenIdentity, error) {
	res, err := k.kube.AuthenticationV1().TokenReviews().Create(ctx, &authv1.TokenReview{
		Spec: authv1.TokenReviewSpec{Token: token, Audiences: audiences},
	}, metav1.CreateOptions{})
	if err != nil {
		return tokenIdentity{}, err
	}
	extra := make(map[string][]string, len(res.Status.User.Extra))
	for k, v := range res.Status.User.Extra {
		extra[k] = []string(v)
	}
	return tokenIdentity{
		Authenticated: res.Status.Authenticated,
		Username:      res.Status.User.Username,
		Audiences:     res.Status.Audiences,
		Extra:         extra,
	}, nil
}

// kubePods is the podGetter backed by the cluster API.
type kubePods struct{ kube kubernetes.Interface }

func (k kubePods) Get(ctx context.Context, ns, name string) (*corev1.Pod, error) {
	return k.kube.CoreV1().Pods(ns).Get(ctx, name, metav1.GetOptions{})
}
