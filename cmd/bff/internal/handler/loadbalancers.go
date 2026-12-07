package handler

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sort"

	authzv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/networkgateway"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/firewall"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/loadbalancer"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// maxLoadBalancerBody caps a load balancer request body.
const maxLoadBalancerBody = 1 << 20

// vpcLoadBalancerGVR is the GVR for VPCLoadBalancer CRs.
var vpcLoadBalancerGVR = schema.GroupVersionResource{
	Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Resource: "vpcloadbalancers",
}

// LoadBalancerHandler reads and writes VPCLoadBalancer CRs. The BFF writes with
// its own identity, so before every write it asks the cluster whether the
// caller may make that change in that namespace (spec decision 28).
type LoadBalancerHandler struct {
	dynClient dynamic.Interface
	k8sClient kubernetes.Interface
	vpcClient vpc.LoadBalancerService
	clusterID string
	// gateways reads what the gateway engine finds Layer2 members from: the
	// gateway, its router pod, VMs and networks. nil leaves them out of the
	// preview.
	gateways client.Reader
	// routerStatus reads a router pod's status; nil reads its status port.
	routerStatus func(context.Context, string) ([]byte, error)
}

// NewLoadBalancerHandler creates a new handler.
func NewLoadBalancerHandler(dynClient dynamic.Interface, k8sClient kubernetes.Interface, vpcClient vpc.LoadBalancerService, clusterID string) *LoadBalancerHandler {
	return &LoadBalancerHandler{dynClient: dynClient, k8sClient: k8sClient, vpcClient: vpcClient, clusterID: clusterID}
}

// HandleLoadBalancers handles /api/v1/loadbalancers: GET lists, POST creates.
func (h *LoadBalancerHandler) HandleLoadBalancers(w http.ResponseWriter, r *http.Request) {
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}
	switch r.Method {
	case http.MethodGet:
		h.list(w, r)
	case http.MethodPost:
		h.create(w, r)
	default:
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
	}
}

// HandleLoadBalancer handles /api/v1/loadbalancers/{name} (GET, PUT, DELETE)
// and /api/v1/loadbalancers/{name}/members (GET).
func (h *LoadBalancerHandler) HandleLoadBalancer(w http.ResponseWriter, r *http.Request) {
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}
	seg := pathSegments(r.URL.Path, "/api/v1/loadbalancers/")
	ns := r.URL.Query().Get("namespace")
	if len(seg) == 0 || ns == "" {
		WriteError(w, http.StatusBadRequest, "name and namespace are required", "MISSING_PARAMS")
		return
	}
	name := seg[0]
	switch {
	case len(seg) == 1 && r.Method == http.MethodGet:
		h.get(w, r, ns, name)
	case len(seg) == 1 && r.Method == http.MethodPut:
		h.update(w, r, ns, name)
	case len(seg) == 1 && r.Method == http.MethodDelete:
		h.delete(w, r, ns, name)
	case len(seg) == 2 && seg[1] == "members" && r.Method == http.MethodGet:
		h.members(w, r, ns, name)
	default:
		WriteError(w, http.StatusMethodNotAllowed, "method not allowed", "METHOD_NOT_ALLOWED")
	}
}

func (h *LoadBalancerHandler) list(w http.ResponseWriter, r *http.Request) {
	list, err := DynFor(r.Context(), h.dynClient).Resource(vpcLoadBalancerGVR).Namespace(r.URL.Query().Get("namespace")).List(r.Context(), metav1.ListOptions{})
	if err != nil {
		writeK8sFailure(w, r, err, "failed to list load balancers", "LIST_FAILED")
		return
	}
	WriteJSON(w, http.StatusOK, list.Items)
}

func (h *LoadBalancerHandler) get(w http.ResponseWriter, r *http.Request, ns, name string) {
	obj, err := DynFor(r.Context(), h.dynClient).Resource(vpcLoadBalancerGVR).Namespace(ns).Get(r.Context(), name, metav1.GetOptions{})
	if err != nil {
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("load balancer %q: %s", name, k8sErrorMessage(err)), code)
		return
	}
	WriteJSON(w, http.StatusOK, obj)
}

func (h *LoadBalancerHandler) create(w http.ResponseWriter, r *http.Request) {
	obj, ok := h.readBody(w, r)
	if !ok {
		return
	}
	ns := obj.GetNamespace()
	if ns == "" {
		ns = r.URL.Query().Get("namespace")
	}
	if ns == "" {
		WriteError(w, http.StatusBadRequest, "namespace is required", "MISSING_PARAMS")
		return
	}
	obj.SetNamespace(ns)
	obj.SetResourceVersion("")
	if status, code, msg := h.callerMay(r, ns, "create", ""); status != 0 {
		WriteError(w, status, msg, code)
		return
	}
	created, err := DynFor(r.Context(), h.dynClient).Resource(vpcLoadBalancerGVR).Namespace(ns).Create(r.Context(), obj, metav1.CreateOptions{})
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to create VPCLoadBalancer", "error", err)
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("failed to create load balancer: %s", k8sErrorMessage(err)), code)
		return
	}
	WriteJSON(w, http.StatusCreated, created)
}

// update replaces the spec of the stored object. The body must carry the
// metadata.generation the caller read: only a spec change moves it, so a
// change someone made in between is refused with 409 instead of being
// overwritten, while the operator's status writes are not (spec decision 30).
func (h *LoadBalancerHandler) update(w http.ResponseWriter, r *http.Request, ns, name string) {
	obj, ok := h.readBody(w, r)
	if !ok {
		return
	}
	// JSON numbers arrive as floats; the typed conversion reads them as int64.
	var sent v1alpha1.VPCLoadBalancer
	_ = runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &sent)
	generation := sent.Generation
	if generation == 0 {
		WriteError(w, http.StatusBadRequest, "metadata.generation is required: send the generation you read", "INVALID_REQUEST")
		return
	}
	if status, code, msg := h.callerMay(r, ns, "update", name); status != 0 {
		WriteError(w, status, msg, code)
		return
	}
	res := DynFor(r.Context(), h.dynClient).Resource(vpcLoadBalancerGVR).Namespace(ns)
	var err error
	// A status write between the read and the update is a conflict on the
	// resource version only; read again and try once more.
	for try := 0; try < 2; try++ {
		var stored *unstructured.Unstructured
		stored, err = res.Get(r.Context(), name, metav1.GetOptions{})
		if err != nil {
			break
		}
		if stored.GetGeneration() != generation {
			WriteError(w, http.StatusConflict, fmt.Sprintf("load balancer %q was changed since you read it; reload to see the change", name), "CONFLICT")
			return
		}
		stored.Object["spec"] = obj.Object["spec"]
		var updated *unstructured.Unstructured
		updated, err = res.Update(r.Context(), stored, metav1.UpdateOptions{})
		if err == nil {
			WriteJSON(w, http.StatusOK, updated)
			return
		}
		if !apierrors.IsConflict(err) {
			break
		}
	}
	slog.ErrorContext(r.Context(), "failed to update VPCLoadBalancer", "name", name, "error", err)
	status, code := mapK8sError(err)
	WriteError(w, status, fmt.Sprintf("failed to update load balancer %q: %s", name, k8sErrorMessage(err)), code)
}

func (h *LoadBalancerHandler) delete(w http.ResponseWriter, r *http.Request, ns, name string) {
	if status, code, msg := h.callerMay(r, ns, "delete", name); status != 0 {
		WriteError(w, status, msg, code)
		return
	}
	if err := DynFor(r.Context(), h.dynClient).Resource(vpcLoadBalancerGVR).Namespace(ns).Delete(r.Context(), name, metav1.DeleteOptions{}); err != nil {
		slog.ErrorContext(r.Context(), "failed to delete VPCLoadBalancer", "name", name, "error", err)
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("failed to delete load balancer %q: %s", name, k8sErrorMessage(err)), code)
		return
	}
	WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// readBody reads a VPCLoadBalancer from the body and makes the operator's
// static checks. It writes the error and returns false when the body is refused.
func (h *LoadBalancerHandler) readBody(w http.ResponseWriter, r *http.Request) (*unstructured.Unstructured, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxLoadBalancerBody)
	var body map[string]interface{}
	if err := ReadJSON(r, &body); err != nil {
		writeBadBody(w, err)
		return nil, false
	}
	obj := &unstructured.Unstructured{Object: body}
	if msg := checkLoadBalancerBody(obj); msg != "" {
		WriteError(w, http.StatusBadRequest, msg, "INVALID_REQUEST")
		return nil, false
	}
	obj.SetGroupVersionKind(schema.GroupVersionKind{Group: vpcLoadBalancerGVR.Group, Version: vpcLoadBalancerGVR.Version, Kind: "VPCLoadBalancer"})
	return obj, true
}

// checkLoadBalancerBody returns what is wrong with a load balancer body, or "".
// It makes the checks the operator makes without an API call (decision 29).
func checkLoadBalancerBody(obj *unstructured.Unstructured) string {
	if _, found := obj.Object["status"]; found {
		return "status is the operator's report and cannot be sent"
	}
	var lb v1alpha1.VPCLoadBalancer
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &lb); err != nil {
		return "the body is not a load balancer: " + err.Error()
	}
	if lb.Spec.Exposure == "" {
		return "spec.exposure is required: public, vpc or segment"
	}
	if err := loadbalancer.Validate(lb.Spec); err != nil {
		return err.Error()
	}
	if _, err := loadbalancer.ChooseEngine(lb.Spec); err != nil {
		return err.Error()
	}
	return ""
}

// callerMay asks the cluster whether the caller may use verb on load balancers
// in ns (and on the one named, if any). It returns a zero status when allowed.
// It fails closed: no caller, no cluster client, or a failed review all refuse.
func (h *LoadBalancerHandler) callerMay(r *http.Request, ns, verb, name string) (int, string, string) {
	user := auth.GetUserFromContext(r.Context())
	if user == nil {
		return http.StatusUnauthorized, "UNAUTHORIZED", "the caller is not identified"
	}
	if h.k8sClient == nil {
		return http.StatusServiceUnavailable, "CLIENT_NOT_CONFIGURED", "cannot check your access: cluster client not configured"
	}
	result, err := h.k8sClient.AuthorizationV1().SubjectAccessReviews().Create(r.Context(), &authzv1.SubjectAccessReview{
		Spec: authzv1.SubjectAccessReviewSpec{
			User:   user.Name,
			Groups: user.Groups,
			ResourceAttributes: &authzv1.ResourceAttributes{
				Namespace: ns, Verb: verb, Group: vpcLoadBalancerGVR.Group, Resource: vpcLoadBalancerGVR.Resource, Name: name,
			},
		},
	}, metav1.CreateOptions{})
	if err != nil {
		slog.ErrorContext(r.Context(), "load balancer access review failed", "error", err)
		return http.StatusServiceUnavailable, "AUTHORIZATION_UNAVAILABLE", "cannot check your access to load balancers"
	}
	if !result.Status.Allowed {
		return http.StatusForbidden, "FORBIDDEN", fmt.Sprintf("you may not %s load balancers in namespace %q", verb, ns)
	}
	return 0, "", ""
}

// HandlePreview handles POST /api/v1/loadbalancers/preview with
// {namespace, pool, gateway}: the VMs the pool would take now, chosen exactly
// as the operator chooses them. With a gateway, VMs on its networks with no
// IPAM are found by the gateway's DHCP leases, as the router finds them; if
// the router cannot be read, leasesUnreadable says such VMs may be missing.
// It writes nothing. Other methods are passed to HandleLoadBalancer, so a load
// balancer named "preview" stays reachable.
func (h *LoadBalancerHandler) HandlePreview(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		h.HandleLoadBalancer(w, r)
		return
	}
	if h.dynClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxLoadBalancerBody)
	var body struct {
		Namespace string          `json:"namespace"`
		Pool      v1alpha1.LBPool `json:"pool"`
		Gateway   string          `json:"gateway"`
	}
	if err := ReadJSON(r, &body); err != nil || body.Namespace == "" {
		WriteError(w, http.StatusBadRequest, "the body must be {namespace, pool}", "INVALID_REQUEST")
		return
	}
	if status, code, msg := h.callerMay(r, body.Namespace, "create", ""); status != 0 {
		WriteError(w, status, msg, code)
		return
	}
	ws, err := h.workloads(r.Context(), body.Namespace)
	if err != nil {
		writeK8sFailure(w, r, err, "failed to list VMs", "LIST_FAILED")
		return
	}
	answer := map[string]interface{}{}
	if body.Gateway != "" {
		leased, readable, err := h.leasedWorkloads(r.Context(), body.Namespace, body.Gateway)
		if err != nil {
			slog.WarnContext(r.Context(), "failed to read the gateway's DHCP lease members", "gateway", body.Gateway, "error", err)
		}
		ws = append(ws, leased...)
		if !readable || err != nil {
			answer["leasesUnreadable"] = true
		}
	}
	type member struct {
		VM      string `json:"vm"`
		Address string `json:"address"`
	}
	members := []member{}
	for addr, vm := range loadbalancer.MemberVMs(body.Pool, body.Namespace, ws) {
		members = append(members, member{VM: vm, Address: addr})
	}
	sort.Slice(members, func(i, j int) bool { return members[i].VM < members[j].VM })
	answer["members"] = members
	WriteJSON(w, http.StatusOK, answer)
}

// leasedWorkloads are the VMs gateway name finds by its DHCP leases. The bool
// is false when the router could not be asked. A gateway that does not exist
// leases nothing.
func (h *LoadBalancerHandler) leasedWorkloads(ctx context.Context, ns, name string) ([]firewall.Workload, bool, error) {
	if h.gateways == nil {
		return nil, false, nil
	}
	gw := &v1alpha1.VPCNetworkGateway{}
	if err := h.gateways.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, gw); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, true, nil
		}
		return nil, false, err
	}
	raw, readable := networkgateway.ActiveRouterStatus(ctx, h.gateways, gw, h.routerStatus)
	if !readable {
		return nil, false, nil
	}
	leased, err := networkgateway.LeasedWorkloads(ctx, h.gateways, gw, raw)
	return leased, err == nil, err
}

// LBMembersView is a load balancer's member health. Source is "vpc" when it
// was read from the VPC now, "status" when it is the operator's last record.
type LBMembersView struct {
	Source  string                  `json:"source"`
	Stale   bool                    `json:"stale"`
	Message string                  `json:"message,omitempty"`
	Pools   []v1alpha1.LBPoolStatus `json:"pools"`
}

// members reads member health live from the VPC (spec decision 31). Only a
// VPC load balancer with the generated name is read. If the VPC cannot be
// read, the operator's last recorded health is returned, marked stale.
func (h *LoadBalancerHandler) members(w http.ResponseWriter, r *http.Request, ns, name string) {
	obj, err := DynFor(r.Context(), h.dynClient).Resource(vpcLoadBalancerGVR).Namespace(ns).Get(r.Context(), name, metav1.GetOptions{})
	if err != nil {
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("load balancer %q: %s", name, k8sErrorMessage(err)), code)
		return
	}
	var lb v1alpha1.VPCLoadBalancer
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &lb); err != nil {
		WriteError(w, http.StatusInternalServerError, "the stored load balancer cannot be read", "READ_FAILED")
		return
	}
	recorded := LBMembersView{Source: "status", Pools: lb.Status.Pools}
	if recorded.Pools == nil {
		recorded.Pools = []v1alpha1.LBPoolStatus{}
	}
	if lb.Status.Engine == "gateway" {
		recorded.Message = "Health is the gateway router's report, refreshed every minute."
		WriteJSON(w, http.StatusOK, recorded)
		return
	}
	v := lb.Status.VPCLoadBalancer
	if v == nil || v.ID == "" {
		recorded.Message = "The VPC load balancer is not created yet."
		WriteJSON(w, http.StatusOK, recorded)
		return
	}
	gen := loadbalancer.GeneratedName(h.clusterID, ns, name)
	if v.Name != gen || h.vpcClient == nil {
		recorded.Message = "Health is the operator's last record."
		WriteJSON(w, http.StatusOK, recorded)
		return
	}
	live, err := h.liveMembers(r.Context(), &lb, v.ID, gen)
	if err != nil {
		slog.WarnContext(r.Context(), "failed to read load balancer health from the VPC", "name", name, "error", err)
		recorded.Stale = true
		recorded.Message = "Health is from the last check, the VPC could not be read now."
		WriteJSON(w, http.StatusOK, recorded)
		return
	}
	WriteJSON(w, http.StatusOK, LBMembersView{Source: "vpc", Pools: live})
}

// liveMembers reads each pool's members and health from the VPC.
func (h *LoadBalancerHandler) liveMembers(ctx context.Context, lb *v1alpha1.VPCLoadBalancer, id, gen string) ([]v1alpha1.LBPoolStatus, error) {
	v, err := h.vpcClient.GetLoadBalancer(ctx, id)
	if err != nil {
		return nil, err
	}
	if v.Name != gen {
		return nil, fmt.Errorf("VPC load balancer %s is named %q, not %q", id, v.Name, gen)
	}
	ws, err := h.workloads(ctx, lb.Namespace)
	if err != nil {
		return nil, err
	}
	byName := map[string]v1alpha1.LBPool{}
	for _, p := range lb.Spec.Pools {
		byName[p.Name] = p
	}
	pools := []v1alpha1.LBPoolStatus{}
	for _, p := range v.Pools {
		states, err := h.vpcClient.ListLoadBalancerPoolMembers(ctx, v.ID, p.ID)
		if err != nil {
			return nil, err
		}
		vmOf := loadbalancer.MemberVMs(byName[p.Name], lb.Namespace, ws)
		ps := v1alpha1.LBPoolStatus{Name: p.Name, Members: []v1alpha1.LBMemberStatus{}}
		for _, s := range states {
			health := s.Health
			if health == "" {
				health = "unknown"
			}
			ps.Members = append(ps.Members, v1alpha1.LBMemberStatus{
				VM: vmOf[s.Address], Address: s.Address, Port: int32(s.Port), Weight: int32(s.Weight), Health: health,
			})
		}
		pools = append(pools, ps)
	}
	return pools, nil
}

// workloads are the VMs of a namespace as the firewall and the operator see them.
func (h *LoadBalancerHandler) workloads(ctx context.Context, ns string) ([]firewall.Workload, error) {
	list, err := DynFor(ctx, h.dynClient).Resource(vpcvmGVR).Namespace(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	vms := make([]v1alpha1.VPCVirtualMachine, 0, len(list.Items))
	for i := range list.Items {
		var vm v1alpha1.VPCVirtualMachine
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(list.Items[i].Object, &vm); err != nil {
			continue
		}
		vms = append(vms, vm)
	}
	return firewall.WorkloadsFromVPCVMs(vms), nil
}
