package handler

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

var vpcvmGVR = schema.GroupVersionResource{
	Group:    "vpc.rovs.ibm.com",
	Version:  "v1alpha1",
	Resource: "vpcvirtualmachines",
}

// VPCVMHandler handles VPCVirtualMachine API operations.
type VPCVMHandler struct {
	dynamicClient dynamic.Interface
}

// NewVPCVMHandler creates a new VPCVMHandler.
func NewVPCVMHandler(dynClient dynamic.Interface) *VPCVMHandler {
	return &VPCVMHandler{dynamicClient: dynClient}
}

// List handles GET /api/v1/vpcvms — lists VPCVirtualMachines across all namespaces.
func (h *VPCVMHandler) List(w http.ResponseWriter, r *http.Request) {
	if h.dynamicClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	namespace := r.URL.Query().Get("namespace")
	var list *unstructured.UnstructuredList
	var err error
	if namespace != "" {
		list, err = DynFor(r.Context(), h.dynamicClient).Resource(vpcvmGVR).Namespace(namespace).List(r.Context(), metav1.ListOptions{})
	} else {
		list, err = DynFor(r.Context(), h.dynamicClient).Resource(vpcvmGVR).List(r.Context(), metav1.ListOptions{})
	}
	if err != nil {
		writeK8sFailure(w, r, err, "failed to list VPCVirtualMachines", "LIST_FAILED")
		return
	}

	items := make([]map[string]interface{}, 0, len(list.Items))
	for i := range list.Items {
		items = append(items, list.Items[i].Object)
	}
	WriteJSON(w, http.StatusOK, items)
}

// Get handles GET /api/v1/vpcvms/{namespace}/{name}.
func (h *VPCVMHandler) Get(w http.ResponseWriter, r *http.Request) {
	ns, name := extractNSName(r.URL.Path, "/api/v1/vpcvms/")
	if ns == "" || name == "" {
		WriteError(w, http.StatusBadRequest, "path must be /api/v1/vpcvms/{namespace}/{name}", "INVALID_PATH")
		return
	}

	if h.dynamicClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	item, err := DynFor(r.Context(), h.dynamicClient).Resource(vpcvmGVR).Namespace(ns).Get(r.Context(), name, metav1.GetOptions{})
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to get VPCVirtualMachine", "namespace", ns, "name", name, "error", err)
		WriteError(w, http.StatusNotFound, "VPCVirtualMachine not found", "NOT_FOUND")
		return
	}

	WriteJSON(w, http.StatusOK, item.Object)
}

// Create handles POST /api/v1/vpcvms.
func (h *VPCVMHandler) Create(w http.ResponseWriter, r *http.Request) {
	var req model.CreateVPCVMRequest
	if err := ReadJSON(r, &req); err != nil {
		writeBadBody(w, err)
		return
	}

	if h.dynamicClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	obj, err := buildVPCVMUnstructured(req)
	if err != nil {
		WriteError(w, http.StatusBadRequest, err.Error(), "INVALID_REQUEST")
		return
	}

	created, err := DynFor(r.Context(), h.dynamicClient).Resource(vpcvmGVR).Namespace(req.Namespace).Create(r.Context(), obj, metav1.CreateOptions{})
	if err != nil {
		slog.ErrorContext(r.Context(), "failed to create VPCVirtualMachine", "error", err)
		status, code := mapK8sError(err)
		WriteError(w, status, "failed to create VPCVirtualMachine: "+k8sErrorMessage(err), code)
		return
	}

	WriteJSON(w, http.StatusCreated, created.Object)
}

// Delete handles DELETE /api/v1/vpcvms/{namespace}/{name}.
func (h *VPCVMHandler) Delete(w http.ResponseWriter, r *http.Request) {
	ns, name := extractNSName(r.URL.Path, "/api/v1/vpcvms/")
	if ns == "" || name == "" {
		WriteError(w, http.StatusBadRequest, "path must be /api/v1/vpcvms/{namespace}/{name}", "INVALID_PATH")
		return
	}

	if h.dynamicClient == nil {
		WriteError(w, http.StatusServiceUnavailable, "dynamic client not configured", "CLIENT_NOT_CONFIGURED")
		return
	}

	if err := DynFor(r.Context(), h.dynamicClient).Resource(vpcvmGVR).Namespace(ns).Delete(r.Context(), name, metav1.DeleteOptions{}); err != nil {
		slog.ErrorContext(r.Context(), "failed to delete VPCVirtualMachine", "namespace", ns, "name", name, "error", err)
		status, code := mapK8sError(err)
		WriteError(w, status, fmt.Sprintf("failed to delete VPCVirtualMachine %s/%s: %s", ns, name, k8sErrorMessage(err)), code)
		return
	}

	WriteJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// buildVPCVMUnstructured constructs the unstructured object for a VPCVirtualMachine CR.
func buildVPCVMUnstructured(req model.CreateVPCVMRequest) (*unstructured.Unstructured, error) {
	// Parse VirtualMachineTemplate from raw JSON into a map
	var vmTemplate map[string]interface{}
	if len(req.VirtualMachineTemplate) > 0 {
		if err := json.Unmarshal(req.VirtualMachineTemplate, &vmTemplate); err != nil {
			return nil, fmt.Errorf("invalid virtualMachineTemplate: %w", err)
		}
	}

	// Convert networks into unstructured form
	networks := make([]interface{}, 0, len(req.Networks))
	for _, n := range req.Networks {
		net := map[string]interface{}{
			"name":    n.Name,
			"cudnRef": n.CUDNRef,
		}
		if n.FloatingIP {
			net["floatingIP"] = true
		}
		if len(n.SecurityGroups) > 0 {
			sgs := make([]interface{}, len(n.SecurityGroups))
			for i, sg := range n.SecurityGroups {
				sgs[i] = sg
			}
			net["securityGroups"] = sgs
		}
		if n.IPConfig != nil {
			ic := map[string]interface{}{}
			if n.IPConfig.Mode != "" {
				ic["mode"] = n.IPConfig.Mode
			}
			if n.IPConfig.Address != "" {
				ic["address"] = n.IPConfig.Address
			}
			if n.IPConfig.PrefixLength != 0 {
				ic["prefixLength"] = int64(n.IPConfig.PrefixLength)
			}
			if n.IPConfig.Gateway != "" {
				ic["gateway"] = n.IPConfig.Gateway
			}
			if len(ic) > 0 {
				net["ipConfig"] = ic
			}
		}
		networks = append(networks, net)
	}

	obj := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "vpc.rovs.ibm.com/v1alpha1",
			"kind":       "VPCVirtualMachine",
			"metadata": map[string]interface{}{
				"name":      req.Name,
				"namespace": req.Namespace,
			},
			"spec": map[string]interface{}{
				"virtualMachineTemplate": vmTemplate,
				"networks":               networks,
			},
		},
	}

	return obj, nil
}

// extractNSName splits a path of the form /prefix/{namespace}/{name} into ns, name.
func extractNSName(path, prefix string) (string, string) {
	rest := strings.TrimPrefix(path, prefix)
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", ""
	}
	return parts[0], parts[1]
}
