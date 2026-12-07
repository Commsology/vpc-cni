package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	authzv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
)

func launcherPod(ns, vm, name string, phase corev1.PodPhase, eph ...corev1.EphemeralContainer) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: map[string]string{"kubevirt.io": "virt-launcher", "vm.kubevirt.io/name": vm}},
		Spec:       corev1.PodSpec{EphemeralContainers: eph},
		Status:     corev1.PodStatus{Phase: phase},
	}
}

func captureCall(t *testing.T, h *CapturesHandler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, bytes.NewBufferString(body))
	req = req.WithContext(auth.WithUserInfo(req.Context(), &auth.UserInfo{Name: "alice"}))
	w := httptest.NewRecorder()
	h.Serve(w, req)
	return w
}

func TestCaptures_StartAddsAnEphemeralContainerAndAudits(t *testing.T) {
	cs, asked := k8sAllowing(func(authzv1.ResourceAttributes) bool { return true })
	_, _ = cs.CoreV1().Pods("ns").Create(context.Background(), launcherPod("ns", "vm1", "virt-launcher-vm1-abc", corev1.PodRunning), metav1.CreateOptions{})
	h := NewCapturesHandler(cs, "img:1")
	w := captureCall(t, h, http.MethodPost, "/api/v1/captures", `{"namespace":"ns","vm":"vm1","seconds":600,"proto":"tcp","port":22}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	pod, _ := cs.CoreV1().Pods("ns").Get(context.Background(), "virt-launcher-vm1-abc", metav1.GetOptions{})
	if len(pod.Spec.EphemeralContainers) != 1 || !strings.HasPrefix(pod.Spec.EphemeralContainers[0].Name, "capture-") {
		t.Fatalf("containers: %+v", pod.Spec.EphemeralContainers)
	}
	if pod.Spec.EphemeralContainers[0].Command[1] != "600" {
		t.Fatalf("seconds not passed: %v", pod.Spec.EphemeralContainers[0].Command)
	}
	if len(*asked) == 0 {
		t.Fatal("the caller's rights must be checked")
	}
}

func TestCaptures_OverAnHourIsRefusedBeforeAnythingElse(t *testing.T) {
	cs, _ := k8sAllowing(func(authzv1.ResourceAttributes) bool { return true })
	h := NewCapturesHandler(cs, "img")
	w := captureCall(t, h, http.MethodPost, "/api/v1/captures", `{"namespace":"ns","vm":"vm1","seconds":3601}`)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status %d", w.Code)
	}
}

func TestCaptures_ACallerWithoutTheRightIsRefused(t *testing.T) {
	cs, _ := k8sAllowing(func(a authzv1.ResourceAttributes) bool { return a.Subresource != "capture" })
	_, _ = cs.CoreV1().Pods("ns").Create(context.Background(), launcherPod("ns", "vm1", "p", corev1.PodRunning), metav1.CreateOptions{})
	h := NewCapturesHandler(cs, "img")
	w := captureCall(t, h, http.MethodPost, "/api/v1/captures", `{"namespace":"ns","vm":"vm1","seconds":60}`)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status %d", w.Code)
	}
	pod, _ := cs.CoreV1().Pods("ns").Get(context.Background(), "p", metav1.GetOptions{})
	if len(pod.Spec.EphemeralContainers) != 0 {
		t.Fatal("nothing may be added")
	}
}

func TestCaptures_OneAtATimePerVM(t *testing.T) {
	cs, _ := k8sAllowing(func(authzv1.ResourceAttributes) bool { return true })
	running := corev1.EphemeralContainer{EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "capture-1"}}
	p := launcherPod("ns", "vm1", "p", corev1.PodRunning, running)
	p.Status.EphemeralContainerStatuses = []corev1.ContainerStatus{{Name: "capture-1", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
	_, _ = cs.CoreV1().Pods("ns").Create(context.Background(), p, metav1.CreateOptions{})
	h := NewCapturesHandler(cs, "img")
	w := captureCall(t, h, http.MethodPost, "/api/v1/captures", `{"namespace":"ns","vm":"vm1","seconds":60}`)
	if w.Code != http.StatusConflict {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
}

func TestCaptures_NoRunningLauncherIs404(t *testing.T) {
	cs, _ := k8sAllowing(func(authzv1.ResourceAttributes) bool { return true })
	_, _ = cs.CoreV1().Pods("ns").Create(context.Background(), launcherPod("ns", "vm1", "p", corev1.PodSucceeded), metav1.CreateOptions{})
	h := NewCapturesHandler(cs, "img")
	if w := captureCall(t, h, http.MethodPost, "/api/v1/captures", `{"namespace":"ns","vm":"vm1","seconds":60}`); w.Code != http.StatusNotFound {
		t.Fatalf("status %d", w.Code)
	}
}

func TestCaptures_NotConfiguredIs503(t *testing.T) {
	h := NewCapturesHandler(fake.NewSimpleClientset(), "")
	if w := captureCall(t, h, http.MethodPost, "/api/v1/captures", `{}`); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d", w.Code)
	}
}

func TestCaptures_ListShowsOnlyCaptureContainers(t *testing.T) {
	cs, _ := k8sAllowing(func(authzv1.ResourceAttributes) bool { return true })
	mk := func(n string) corev1.EphemeralContainer {
		return corev1.EphemeralContainer{EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: n}}
	}
	p := launcherPod("ns", "vm1", "p", corev1.PodRunning, mk("capture-5"), mk("debugger"))
	p.Status.EphemeralContainerStatuses = []corev1.ContainerStatus{{Name: "capture-5", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{}}}}
	_, _ = cs.CoreV1().Pods("ns").Create(context.Background(), p, metav1.CreateOptions{})
	h := NewCapturesHandler(cs, "img")
	w := captureCall(t, h, http.MethodGet, "/api/v1/captures?namespace=ns&vm=vm1", "")
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var out []CaptureInfo
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || len(out) != 1 || out[0].Name != "capture-5" || out[0].State != "finished" {
		t.Fatalf("got %s", w.Body)
	}
}

func TestCaptures_LogNeedsTheRightAndIsBounded(t *testing.T) {
	cs, _ := k8sAllowing(func(a authzv1.ResourceAttributes) bool { return a.Subresource != "capture" })
	_, _ = cs.CoreV1().Pods("ns").Create(context.Background(), launcherPod("ns", "vm1", "p", corev1.PodRunning), metav1.CreateOptions{})
	h := NewCapturesHandler(cs, "img")
	if w := captureCall(t, h, http.MethodGet, "/api/v1/captures/ns/vm1/capture-5/log", ""); w.Code != http.StatusForbidden {
		t.Fatalf("status %d", w.Code)
	}
	if w := captureCall(t, h, http.MethodGet, "/api/v1/captures/ns/vm1/debugger/log", ""); w.Code != http.StatusBadRequest {
		t.Fatalf("a non-capture container must be refused, got %d", w.Code)
	}
}

func TestCaptures_TheRightAskedIsTheConsoleCaptureRight(t *testing.T) {
	cs, asked := k8sAllowing(func(authzv1.ResourceAttributes) bool { return true })
	_, _ = cs.CoreV1().Pods("ns").Create(context.Background(), launcherPod("ns", "vm1", "p", corev1.PodRunning), metav1.CreateOptions{})
	h := NewCapturesHandler(cs, "img")
	captureCall(t, h, http.MethodGet, "/api/v1/captures?namespace=ns&vm=vm1", "")
	captureCall(t, h, http.MethodGet, "/api/v1/captures/ns/vm1/capture-5/log", "")
	captureCall(t, h, http.MethodPost, "/api/v1/captures", `{"namespace":"ns","vm":"vm1","seconds":60}`)
	if len(*asked) != 3 {
		t.Fatalf("every capture request must be checked, asked %d times", len(*asked))
	}
	for _, sar := range *asked {
		ra := sar.Spec.ResourceAttributes
		if ra.Group != "vpc.rovs.ibm.com" || ra.Resource != "vpcnetworking" || ra.Subresource != "capture" || ra.Verb != "create" {
			t.Fatalf("wrong right asked: %+v", ra)
		}
	}
}
