package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	authzv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/traceflow"
)

type execCall struct {
	ns, pod, container string
	cmd                []string
}

type fakeExec struct {
	mu     sync.Mutex
	calls  []execCall
	stdout string
	stderr string
	exit   int
	err    error
	block  chan struct{}
}

func (f *fakeExec) Exec(_ context.Context, ns, pod, container string, cmd []string) (string, string, int, error) {
	f.mu.Lock()
	f.calls = append(f.calls, execCall{ns, pod, container, cmd})
	f.mu.Unlock()
	if f.block != nil {
		<-f.block
	}
	return f.stdout, f.stderr, f.exit, f.err
}

func (f *fakeExec) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

var isController = true

func routerPod(ns, gw, name string, ready bool, labels map[string]string) *corev1.Pod {
	l := map[string]string{"app": "vng-" + gw, "vpc.rovs.ibm.com/managed-by": "networkgateway"}
	for k, v := range labels {
		l[k] = v
	}
	return &corev1.Pod{
		Spec:       corev1.PodSpec{ServiceAccountName: "vng-router"},
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: l, OwnerReferences: []metav1.OwnerReference{{APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCNetworkGateway", Name: gw, UID: "uid-" + types.UID(gw), Controller: &isController}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{Name: "gateway", Ready: ready}}},
	}
}

// probeTrace is a canned trace: a Layer2 VM behind gateway gw1, a gateway hop
// that allows, and a verdict of allowed.
func probeTrace(verdict traceflow.Verdict, hops []traceflow.Hop, srcGateway string) func(context.Context, url.Values) (traceflow.Result, traceflow.Inputs, *traceFailure) {
	return func(context.Context, url.Values) (traceflow.Result, traceflow.Inputs, *traceFailure) {
		in := traceflow.Inputs{
			Packet: traceflow.Packet{Proto: "tcp", DstPort: 443},
			Src:    traceflow.End{VM: &traceflow.VMRef{Namespace: "ns", Name: "vm"}, Address: "10.9.0.5", Topology: "layer2", Gateway: srcGateway},
			Dst:    traceflow.End{Address: "10.1.2.3"},
		}
		if srcGateway != "" {
			_, name, _ := strings.Cut(srcGateway, "/")
			gw := &v1alpha1.VPCNetworkGateway{}
			gw.Namespace, gw.Name, gw.UID = "ns", name, types.UID("uid-"+name)
			in.Gateways = map[string]*v1alpha1.VPCNetworkGateway{srcGateway: gw}
		}
		if q := in.Packet.Proto; q == "" {
			in.Packet.Proto = "tcp"
		}
		return traceflow.Result{Verdict: verdict, Hops: hops, FirstBlock: -1, Path: "Layer2 VM through its gateway"}, in, nil
	}
}

func gwAllowHops() []traceflow.Hop {
	return []traceflow.Hop{
		{Layer: "ovn", Kind: "ovnPolicy", Decision: traceflow.Allow},
		{Layer: "gateway", Kind: "gatewayFirewall", Decision: traceflow.Allow},
		{Layer: "vpc", Kind: "securityGroup", Decision: traceflow.Allow},
	}
}

type probeFixture struct {
	h     *ProbeHandler
	exec  *fakeExec
	asked *[]authzv1.SubjectAccessReview
	clock *time.Time
}

func newProbeFixture(t *testing.T, allow bool, pods ...*corev1.Pod) *probeFixture {
	t.Helper()
	cs, asked := k8sAllowing(func(authzv1.ResourceAttributes) bool { return allow })
	for _, p := range pods {
		if _, err := cs.CoreV1().Pods(p.Namespace).Create(context.Background(), p, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	ex := &fakeExec{}
	now := time.Date(2026, 11, 6, 10, 0, 0, 0, time.UTC)
	h := NewProbeHandler(true, cs, ex, probeTrace(traceflow.Allowed, gwAllowHops(), "ns/gw1")).WithRouterServiceAccount("vng-router")
	h.now = func() time.Time { return now }
	return &probeFixture{h: h, exec: ex, asked: asked, clock: &now}
}

func (f *probeFixture) post(query string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/traceflow/probe?"+query, nil)
	req = req.WithContext(auth.WithUserInfo(req.Context(), &auth.UserInfo{Name: "alice"}))
	w := httptest.NewRecorder()
	f.h.Serve(w, req)
	return w
}

const probeQuery = "src=ns/vm&dst=10.1.2.3&proto=tcp&port=443"

func TestProbe_OffByDefaultSendsNothing(t *testing.T) {
	f := newProbeFixture(t, true, routerPod("ns", "gw1", "vng-gw1", true, nil))
	f.h.enabled = false
	w := f.post(probeQuery)
	if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), "TRACE_PROBE_DISABLED") {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	if f.exec.count() != 0 || len(*f.asked) != 0 {
		t.Fatal("a disabled probe must neither check rights nor run anything")
	}
}

func TestProbe_GETSaysWhetherItIsOn(t *testing.T) {
	f := newProbeFixture(t, true)
	w := httptest.NewRecorder()
	f.h.Serve(w, httptest.NewRequest(http.MethodGet, "/api/v1/traceflow/probe", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"enabled":true`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	f.h.enabled = false
	w = httptest.NewRecorder()
	f.h.Serve(w, httptest.NewRequest(http.MethodGet, "/api/v1/traceflow/probe", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"enabled":false`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestProbe_NeedsTheProbeRight(t *testing.T) {
	f := newProbeFixture(t, false, routerPod("ns", "gw1", "vng-gw1", true, nil))
	w := f.post(probeQuery)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "TRACE_PROBE_FORBIDDEN") {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	if f.exec.count() != 0 {
		t.Fatal("nothing may run without the right")
	}
	ra := (*f.asked)[0].Spec.ResourceAttributes
	if ra.Group != "vpc.rovs.ibm.com" || ra.Resource != "vpcnetworking" || ra.Subresource != "traceprobe" || ra.Verb != "create" {
		t.Fatalf("asked %+v", ra)
	}
}

func TestProbe_SendsOnePacketFromTheRouterAndComparesIt(t *testing.T) {
	f := newProbeFixture(t, true, routerPod("ns", "gw1", "vng-gw1", true, nil))
	f.exec.exit, f.exec.stderr = 0, "Ncat: Connected to 10.1.2.3:443."
	w := f.post(probeQuery)
	if w.Code != 200 {
		t.Fatalf("status %d %s", w.Code, w.Body)
	}
	if f.exec.count() != 1 {
		t.Fatalf("calls %d", f.exec.count())
	}
	c := f.exec.calls[0]
	if c.ns != "ns" || c.pod != "vng-gw1" || c.container != "gateway" || strings.Join(c.cmd, " ") != "nc -z -w 3 10.1.2.3 443" {
		t.Fatalf("call %+v", c)
	}
	body := w.Body.String()
	for _, want := range []string{`"sent":true`, `"evidence":"measured"`, `"outcome":"reached"`, `"agreement":"agrees"`, `"from":"vng-gw1"`} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %s: %s", want, body)
		}
	}
}

func TestProbe_ADisagreementIsShownNotHidden(t *testing.T) {
	f := newProbeFixture(t, true, routerPod("ns", "gw1", "vng-gw1", true, nil))
	f.exec.exit, f.exec.stderr = 1, "Ncat: Connection timed out."
	w := f.post(probeQuery)
	if !strings.Contains(w.Body.String(), `"agreement":"differs"`) || !strings.Contains(w.Body.String(), `"verdict":"allowed"`) {
		t.Fatalf("%s", w.Body)
	}
}

func TestProbe_ADenyBeforeTheRouterIsOutsideWhatTheProbeCrosses(t *testing.T) {
	hops := []traceflow.Hop{
		{Layer: "ovn", Kind: "ovnPolicy", Decision: traceflow.Deny},
		{Layer: "gateway", Kind: "gatewayFirewall", Decision: traceflow.Allow},
	}
	f := newProbeFixture(t, true, routerPod("ns", "gw1", "vng-gw1", true, nil))
	f.h.trace = probeTrace(traceflow.Blocked, hops, "ns/gw1")
	f.exec.exit, f.exec.stderr = 0, "Ncat: Connected"
	w := f.post(probeQuery)
	if !strings.Contains(w.Body.String(), `"scopeVerdict":"allowed"`) || !strings.Contains(w.Body.String(), `"agreement":"agrees"`) {
		t.Fatalf("%s", w.Body)
	}
}

func TestProbe_NoGatewayOnThePathMeansNoProbe(t *testing.T) {
	f := newProbeFixture(t, true, routerPod("ns", "gw1", "vng-gw1", true, nil))
	f.h.trace = probeTrace(traceflow.Allowed, gwAllowHops(), "")
	w := f.post(probeQuery)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"sent":false`) || !strings.Contains(w.Body.String(), "no router") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if f.exec.count() != 0 {
		t.Fatal("must not send")
	}
}

func TestProbe_UDPAndRangesAreRefusedBeforeSending(t *testing.T) {
	f := newProbeFixture(t, true, routerPod("ns", "gw1", "vng-gw1", true, nil))
	f.h.trace = func(context.Context, url.Values) (traceflow.Result, traceflow.Inputs, *traceFailure) {
		_, in, _ := probeTrace(traceflow.Allowed, gwAllowHops(), "ns/gw1")(context.Background(), nil)
		in.Packet.Proto = "udp"
		return traceflow.Result{Verdict: traceflow.Allowed, Hops: gwAllowHops()}, in, nil
	}
	w := f.post("src=ns/vm&dst=10.1.2.3&proto=udp&port=53")
	if w.Code != http.StatusBadRequest || f.exec.count() != 0 {
		t.Fatalf("%d calls %d", w.Code, f.exec.count())
	}
}

func TestProbe_TraceFailuresPassThrough(t *testing.T) {
	f := newProbeFixture(t, true)
	f.h.trace = func(context.Context, url.Values) (traceflow.Result, traceflow.Inputs, *traceFailure) {
		return traceflow.Result{}, traceflow.Inputs{}, &traceFailure{status: 404, code: "NOT_FOUND", msg: "no such VM", err: errors.New("x")}
	}
	if w := f.post(probeQuery); w.Code != 404 {
		t.Fatalf("%d", w.Code)
	}
}

func TestProbe_PicksTheActiveReadyMemberOfAnHAGateway(t *testing.T) {
	f := newProbeFixture(t, true,
		routerPod("ns", "gw1", "vng-gw1", true, map[string]string{"vpc.rovs.ibm.com/ha-role": "standby"}),
		routerPod("ns", "gw1", "vng-gw1-1", true, map[string]string{"vpc.rovs.ibm.com/ha-role": "active"}),
	)
	f.post(probeQuery)
	if f.exec.count() != 1 || f.exec.calls[0].pod != "vng-gw1-1" {
		t.Fatalf("calls %+v", f.exec.calls)
	}
}

func TestProbe_WontGuessBetweenTwoReadyPodsOrUseANotReadyOne(t *testing.T) {
	f := newProbeFixture(t, true, routerPod("ns", "gw1", "vng-gw1", true, nil), routerPod("ns", "gw1", "vngb-gw1", true, nil))
	w := f.post(probeQuery)
	if !strings.Contains(w.Body.String(), `"sent":false`) || f.exec.count() != 0 {
		t.Fatalf("%s", w.Body)
	}
	f = newProbeFixture(t, true, routerPod("ns", "gw1", "vng-gw1", false, nil))
	w = f.post(probeQuery)
	if !strings.Contains(w.Body.String(), `"sent":false`) || f.exec.count() != 0 {
		t.Fatalf("%s", w.Body)
	}
}

func TestProbe_AForgedPodIsRefused(t *testing.T) {
	forge := map[string]func(p *corev1.Pod){
		"right name, wrong UID":              func(p *corev1.Pod) { p.OwnerReferences[0].UID = "someone-else" },
		"not the controller":                 func(p *corev1.Pod) { p.OwnerReferences[0].Controller = nil },
		"wrong kind":                         func(p *corev1.Pod) { p.OwnerReferences[0].Kind = "ReplicaSet" },
		"wrong API group":                    func(p *corev1.Pod) { p.OwnerReferences[0].APIVersion = "evil.example/v1" },
		"a name the operator never":          func(p *corev1.Pod) { p.Name = "attacker-pod" },
		"right owner, other service account": func(p *corev1.Pod) { p.Spec.ServiceAccountName = "default" },
	}
	for name, mutate := range forge {
		p := routerPod("ns", "gw1", "vng-gw1", true, nil)
		mutate(p)
		f := newProbeFixture(t, true, p)
		w := f.post(probeQuery)
		if !strings.Contains(w.Body.String(), `"sent":false`) || f.exec.count() != 0 {
			t.Errorf("%s: sent from a forged pod: %s", name, w.Body)
		}
	}
}

func TestProbe_OnlyAPodTheGatewayOwnsIsUsed(t *testing.T) {
	stray := routerPod("ns", "gw1", "stray", true, nil)
	stray.OwnerReferences = nil
	f := newProbeFixture(t, true, stray)
	w := f.post(probeQuery)
	if !strings.Contains(w.Body.String(), `"sent":false`) || f.exec.count() != 0 {
		t.Fatalf("%s", w.Body)
	}
}

func TestProbe_WithoutAConfiguredServiceAccountOnlyTheOwnerIsChecked(t *testing.T) {
	p := routerPod("ns", "gw1", "vng-gw1", true, nil)
	p.Spec.ServiceAccountName = "default"
	f := newProbeFixture(t, true, p)
	f.h.WithRouterServiceAccount("")
	f.post(probeQuery)
	if f.exec.count() != 1 {
		t.Fatalf("calls %d", f.exec.count())
	}
}

func TestProbe_AFailedExecIsReportedAndNeverRetried(t *testing.T) {
	f := newProbeFixture(t, true, routerPod("ns", "gw1", "vng-gw1", true, nil))
	f.exec.err = errors.New("connection lost")
	w := f.post(probeQuery)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"outcome":"failed"`) || !strings.Contains(w.Body.String(), `"agreement":"not-compared"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if f.exec.count() != 1 {
		t.Fatalf("a failed probe must not be sent again: %d calls", f.exec.count())
	}
}

func TestProbe_OneEveryFiveSecondsAndThirtyAnHour(t *testing.T) {
	f := newProbeFixture(t, true, routerPod("ns", "gw1", "vng-gw1", true, nil))
	if w := f.post(probeQuery); w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
	if w := f.post(probeQuery); w.Code != http.StatusTooManyRequests {
		t.Fatalf("a second probe at once: %d", w.Code)
	}
	for i := 0; i < 29; i++ {
		*f.clock = f.clock.Add(6 * time.Second)
		if w := f.post(probeQuery); w.Code != 200 {
			t.Fatalf("probe %d: %d %s", i+2, w.Code, w.Body)
		}
	}
	*f.clock = f.clock.Add(6 * time.Second)
	if w := f.post(probeQuery); w.Code != http.StatusTooManyRequests {
		t.Fatalf("the 31st within the hour: %d", w.Code)
	}
	*f.clock = f.clock.Add(time.Hour)
	if w := f.post(probeQuery); w.Code != 200 {
		t.Fatalf("after the hour: %d", w.Code)
	}
}

func TestProbe_ARefusedOrUnsentRequestDoesNotUseTheQuota(t *testing.T) {
	f := newProbeFixture(t, true, routerPod("ns", "gw1", "vng-gw1", true, nil))
	f.h.trace = probeTrace(traceflow.Allowed, gwAllowHops(), "")
	f.post(probeQuery) // not sent: no gateway
	f.h.trace = probeTrace(traceflow.Allowed, gwAllowHops(), "ns/gw1")
	if w := f.post(probeQuery); w.Code != 200 {
		t.Fatalf("%d", w.Code)
	}
}

func TestProbe_OnlyOneAtATime(t *testing.T) {
	f := newProbeFixture(t, true, routerPod("ns", "gw1", "vng-gw1", true, nil))
	f.exec.block = make(chan struct{})
	done := make(chan int)
	go func() { done <- f.post(probeQuery).Code }()
	for f.exec.count() == 0 {
		time.Sleep(time.Millisecond)
	}
	*f.clock = f.clock.Add(time.Minute)
	if w := f.post(probeQuery); w.Code != http.StatusTooManyRequests {
		t.Fatalf("while one is in flight: %d", w.Code)
	}
	close(f.exec.block)
	if c := <-done; c != 200 {
		t.Fatalf("%d", c)
	}
}

func TestProbe_OnlyPOSTSends(t *testing.T) {
	f := newProbeFixture(t, true)
	w := httptest.NewRecorder()
	f.h.Serve(w, httptest.NewRequest(http.MethodPut, "/api/v1/traceflow/probe", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("%d", w.Code)
	}
}

// A VM's packet leaves its gateway with the floating IP, which the uplink does
// not translate for the router's own packets: the probe is sent from it too.
func TestProbe_IsSentFromTheAddressTheGatewayGivesTheVMsPacket(t *testing.T) {
	f := newProbeFixture(t, true, routerPod("ns", "gw1", "vng-gw1", true, nil))
	inner := f.h.trace
	f.h.trace = func(ctx context.Context, v url.Values) (traceflow.Result, traceflow.Inputs, *traceFailure) {
		res, in, fail := inner(ctx, v)
		gw := in.Gateways["ns/gw1"]
		gw.Spec.Uplink = &v1alpha1.UplinkSpec{}
		gw.Spec.NAT = &v1alpha1.GatewayNAT{SNAT: []v1alpha1.SNATRule{{Source: "10.9.0.0/24"}}}
		gw.Status.FloatingIP = "203.0.113.204"
		return res, in, fail
	}
	f.exec.exit, f.exec.stderr = 0, "Ncat: Connected to 10.1.2.3:443."
	w := f.post(probeQuery)
	if f.exec.count() != 1 {
		t.Fatalf("calls %d: %s", f.exec.count(), w.Body)
	}
	if got := strings.Join(f.exec.calls[0].cmd, " "); got != "nc -z -w 3 -s 203.0.113.204 10.1.2.3 443" {
		t.Fatalf("command %q", got)
	}
	if !strings.Contains(w.Body.String(), `"command":"nc -z -w 3 -s 203.0.113.204 10.1.2.3 443"`) {
		t.Errorf("the answer does not show the source: %s", w.Body)
	}
}
