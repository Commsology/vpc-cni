package handler

import (
	"context"
	"fmt"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
)

const primaryNamespaceLabel = "k8s.ovn.org/primary-user-defined-network"

// errClientNotConfigured marks a check that cannot run because the Kubernetes
// client is missing. The caller answers 503 rather than 400.
var errClientNotConfigured = fmt.Errorf("kubernetes client not configured")

// checkCUDNTargets applies the create rules for a cluster network: it must name
// its namespaces, and a Primary network may only go in namespaces made for it
// that do not already have one. The error text is the 400 message.
func (h *NetworkHandler) checkCUDNTargets(ctx context.Context, req model.CreateNetworkRequest) error {
	var targets []string
	blank, named := false, false
	for _, ns := range req.TargetNamespaces {
		ns = strings.TrimSpace(ns)
		if ns == "" {
			blank = true
			continue
		}
		named = true
		targets = append(targets, ns)
	}
	if !named {
		return fmt.Errorf("at least one target namespace is required")
	}
	if blank {
		return fmt.Errorf("target namespace names cannot be blank")
	}

	if req.Role != "Primary" {
		return nil
	}
	if req.Topology == "LocalNet" {
		return fmt.Errorf("a LocalNet network cannot have the Primary role")
	}
	if h.k8sClient == nil {
		return errClientNotConfigured
	}

	cudns, err := h.dynamicClient.Resource(cudnGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("could not list existing networks: %w", err)
	}
	udns, err := h.dynamicClient.Resource(udnGVR).List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("could not list existing networks: %w", err)
	}

	seen := map[string]bool{}
	for _, name := range targets {
		if seen[name] {
			continue
		}
		seen[name] = true

		ns, err := h.k8sClient.CoreV1().Namespaces().Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("namespace %q does not exist", name)
		}
		if err != nil {
			return fmt.Errorf("could not read namespace %q: %w", name, err)
		}
		if _, ok := ns.Labels[primaryNamespaceLabel]; !ok {
			return fmt.Errorf("namespace %q cannot take a Primary network: it was not created with the label %s", name, primaryNamespaceLabel)
		}

		for i := range cudns.Items {
			item := &cudns.Items[i]
			if unstructuredToNetworkDef(item, "ClusterUserDefinedNetwork").Role != "Primary" {
				continue
			}
			var sel metav1.LabelSelector
			if raw, ok := item.Object["spec"].(map[string]interface{})["namespaceSelector"].(map[string]interface{}); ok {
				if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &sel); err != nil {
					return fmt.Errorf("could not read the namespace selector of ClusterUserDefinedNetwork %s: %w", item.GetName(), err)
				}
			}
			s, err := metav1.LabelSelectorAsSelector(&sel)
			if err != nil {
				return fmt.Errorf("could not read the namespace selector of ClusterUserDefinedNetwork %s: %w", item.GetName(), err)
			}
			if s.Matches(labels.Set(ns.Labels)) {
				return fmt.Errorf("namespace %q already has a Primary network: ClusterUserDefinedNetwork %s", name, item.GetName())
			}
		}
		for i := range udns.Items {
			item := &udns.Items[i]
			if item.GetNamespace() == name && unstructuredToNetworkDef(item, "UserDefinedNetwork").Role == "Primary" {
				return fmt.Errorf("namespace %q already has a Primary network: UserDefinedNetwork %s", name, item.GetName())
			}
		}
	}
	return nil
}
