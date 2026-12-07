package handler

import (
	"io"
	"log/slog"
	"net/http"
	"time"

	authzv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/capture"
)

// maxCaptureLogBytes bounds one download of a capture's text.
const maxCaptureLogBytes = 64 << 20

// CapturesHandler records the packet headers of one VM for a short time, by
// adding an ephemeral container to its virt-launcher pod. The BFF's own
// service account does the pod work, after the BFF asks the cluster whether the
// caller holds the capture right (create on vpcnetworking/capture, which only
// the console admin role carries). The admin role itself holds no pod right, and
// an admission policy lets only the BFF add a container of exactly this shape.
type CapturesHandler struct {
	k8s   kubernetes.Interface
	image string
}

// NewCapturesHandler returns the handler. An empty image switches captures off.
func NewCapturesHandler(k8s kubernetes.Interface, image string) *CapturesHandler {
	return &CapturesHandler{k8s: k8s, image: image}
}

// CaptureInfo describes one capture container.
type CaptureInfo struct {
	Name      string `json:"name"`
	Pod       string `json:"pod"`
	Namespace string `json:"namespace"`
	VM        string `json:"vm"`
	State     string `json:"state"` // running, finished or waiting
}

// Serve handles POST/GET /api/v1/captures and GET
// /api/v1/captures/{ns}/{vm}/{container}/log.
func (h *CapturesHandler) Serve(w http.ResponseWriter, r *http.Request) {
	if h.image == "" || h.k8s == nil {
		WriteError(w, http.StatusServiceUnavailable, "traffic capture is not enabled", "CAPTURE_DISABLED")
		return
	}
	seg := pathSegments(r.URL.Path, "/api/v1/captures")
	switch {
	case len(seg) == 0 && r.Method == http.MethodPost:
		h.start(w, r)
	case len(seg) == 0 && r.Method == http.MethodGet:
		h.list(w, r)
	case len(seg) == 4 && seg[3] == "log" && r.Method == http.MethodGet:
		h.log(w, r, seg[0], seg[1], seg[2])
	default:
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
	}
}

// may asks the cluster whether the caller holds the capture right.
func (h *CapturesHandler) may(r *http.Request, ns string) (int, string, string) {
	user := auth.GetUserFromContext(r.Context())
	if user == nil {
		return http.StatusUnauthorized, "UNAUTHORIZED", "unauthorized"
	}
	res, err := h.k8s.AuthorizationV1().SubjectAccessReviews().Create(r.Context(), &authzv1.SubjectAccessReview{
		Spec: authzv1.SubjectAccessReviewSpec{
			User: user.Name, Groups: user.Groups, UID: user.UID, Extra: user.ReviewExtra(),
			ResourceAttributes: &authzv1.ResourceAttributes{
				Group: "vpc.rovs.ibm.com", Resource: "vpcnetworking", Subresource: "capture", Verb: "create",
			},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		slog.ErrorContext(r.Context(), "capture access review failed", "error", err)
		return http.StatusServiceUnavailable, "AUTHORIZATION_UNAVAILABLE", "cannot check access"
	}
	if !res.Status.Allowed {
		slog.WarnContext(r.Context(), "audit: traffic capture refused", "audit", true, "user", user.Name, "namespace", ns)
		return http.StatusForbidden, "CAPTURE_FORBIDDEN", "only administrators with the capture right can use traffic capture"
	}
	return 0, "", ""
}

// launcher finds the running virt-launcher pod of a VM.
func (h *CapturesHandler) launcher(r *http.Request, ns, vm string) (*corev1.Pod, int, string, string) {
	pods, err := h.k8s.CoreV1().Pods(ns).List(r.Context(), metav1.ListOptions{
		LabelSelector: "kubevirt.io=virt-launcher,vm.kubevirt.io/name=" + vm,
	})
	if err != nil {
		slog.ErrorContext(r.Context(), "listing launcher pods failed", "error", err)
		status, code := mapK8sError(err)
		return nil, status, code, "cannot list the VM's pods"
	}
	var found *corev1.Pod
	for i := range pods.Items {
		if pods.Items[i].Status.Phase != corev1.PodRunning {
			continue
		}
		if found != nil {
			return nil, http.StatusConflict, "VM_MIGRATING", "the VM has two running pods (a migration); try again when it ends"
		}
		found = &pods.Items[i]
	}
	if found == nil {
		return nil, http.StatusNotFound, "NO_RUNNING_POD", "the VM has no running virt-launcher pod"
	}
	return found, 0, "", ""
}

func captureState(pod *corev1.Pod, name string) string {
	for _, s := range pod.Status.EphemeralContainerStatuses {
		if s.Name != name {
			continue
		}
		switch {
		case s.State.Terminated != nil:
			return "finished"
		case s.State.Running != nil:
			return "running"
		}
	}
	return "waiting"
}

func captureInfos(pod *corev1.Pod, vm string) []CaptureInfo {
	var out []CaptureInfo
	for _, c := range pod.Spec.EphemeralContainers {
		if capture.IsCaptureName(c.Name) {
			out = append(out, CaptureInfo{Name: c.Name, Pod: pod.Name, Namespace: pod.Namespace, VM: vm, State: captureState(pod, c.Name)})
		}
	}
	return out
}

func (h *CapturesHandler) start(w http.ResponseWriter, r *http.Request) {
	var req capture.Request
	if err := ReadJSON(r, &req); err != nil {
		writeBadBody(w, err)
		return
	}
	// The limits come first: nothing about the cluster is asked for a request
	// that can never be allowed.
	if err := req.Validate(); err != nil {
		WriteError(w, http.StatusBadRequest, err.Error(), "INVALID_CAPTURE")
		return
	}
	if status, code, msg := h.may(r, req.Namespace); status != 0 {
		WriteError(w, status, msg, code)
		return
	}
	pod, status, code, msg := h.launcher(r, req.Namespace, req.VM)
	if pod == nil {
		WriteError(w, status, msg, code)
		return
	}
	for _, c := range captureInfos(pod, req.VM) {
		if c.State != "finished" {
			WriteError(w, http.StatusConflict, "a capture is already running on this VM: "+c.Name, "CAPTURE_RUNNING")
			return
		}
	}
	c := req.Container(h.image, time.Now())
	pod.Spec.EphemeralContainers = append(pod.Spec.EphemeralContainers, c)
	if _, err := h.k8s.CoreV1().Pods(pod.Namespace).UpdateEphemeralContainers(r.Context(), pod.Name, pod, metav1.UpdateOptions{}); err != nil {
		writeK8sFailure(w, r, err, "cannot start the capture", "CAPTURE_FAILED")
		return
	}
	user := auth.GetUserFromContext(r.Context())
	slog.InfoContext(r.Context(), "audit: traffic capture started",
		"audit", true, "user", user.Name, "namespace", pod.Namespace, "vm", req.VM, "pod", pod.Name,
		"container", c.Name, "seconds", req.Seconds, "proto", req.Proto, "port", req.Port, "peer", req.Peer)
	WriteJSON(w, http.StatusCreated, CaptureInfo{Name: c.Name, Pod: pod.Name, Namespace: pod.Namespace, VM: req.VM, State: "waiting"})
}

func (h *CapturesHandler) list(w http.ResponseWriter, r *http.Request) {
	ns, vm := r.URL.Query().Get("namespace"), r.URL.Query().Get("vm")
	if ns == "" || vm == "" {
		WriteError(w, http.StatusBadRequest, "namespace and vm are required", "MISSING_PARAMS")
		return
	}
	if status, code, msg := h.may(r, ns); status != 0 {
		WriteError(w, status, msg, code)
		return
	}
	pod, status, code, msg := h.launcher(r, ns, vm)
	if pod == nil {
		if status == http.StatusNotFound {
			WriteJSON(w, http.StatusOK, []CaptureInfo{})
			return
		}
		WriteError(w, status, msg, code)
		return
	}
	out := captureInfos(pod, vm)
	if out == nil {
		out = []CaptureInfo{}
	}
	WriteJSON(w, http.StatusOK, out)
}

func (h *CapturesHandler) log(w http.ResponseWriter, r *http.Request, ns, vm, container string) {
	if !capture.IsCaptureName(container) {
		WriteError(w, http.StatusBadRequest, "not a capture container", "INVALID_CAPTURE")
		return
	}
	if status, code, msg := h.may(r, ns); status != 0 {
		WriteError(w, status, msg, code)
		return
	}
	pod, status, code, msg := h.launcher(r, ns, vm)
	if pod == nil {
		WriteError(w, status, msg, code)
		return
	}
	stream, err := h.k8s.CoreV1().Pods(ns).GetLogs(pod.Name, &corev1.PodLogOptions{Container: container, LimitBytes: &[]int64{maxCaptureLogBytes}[0]}).Stream(r.Context())
	if err != nil {
		writeK8sFailure(w, r, err, "cannot read the capture", "CAPTURE_READ_FAILED")
		return
	}
	defer func() { _ = stream.Close() }()
	user := auth.GetUserFromContext(r.Context())
	slog.InfoContext(r.Context(), "audit: traffic capture read", "audit", true, "user", user.Name, "namespace", ns, "vm", vm, "container", container)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="`+container+`.txt"`)
	_, _ = io.Copy(w, stream)
}
