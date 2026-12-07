package networkgateway

import (
	"context"
	"fmt"
	"reflect"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

var podMonitorGVK = schema.GroupVersionKind{Group: "monitoring.coreos.com", Version: "v1", Kind: "PodMonitor"}

// podMonitorName is the name of the gateway's PodMonitor, in the gateway's namespace.
func podMonitorName(gw *v1alpha1.VPCNetworkGateway) string { return "vng-" + gw.Name + "-router" }

func wantsPodMonitor(gw *v1alpha1.VPCNetworkGateway, interval string) bool {
	return interval != "" && gw.Spec.Metrics != nil && gw.Spec.Metrics.Enabled
}

func podMonitorControlledBy(pm *unstructured.Unstructured, gw *v1alpha1.VPCNetworkGateway) bool {
	for _, o := range pm.GetOwnerReferences() {
		if o.UID == gw.UID && o.Kind == "VPCNetworkGateway" && o.Name == gw.Name {
			return true
		}
	}
	return false
}

// ensurePodMonitor keeps one PodMonitor in the gateway's own namespace, owned
// by the gateway, that scrapes the metrics sidecar of its router pods. OpenShift
// user workload monitoring scrapes only the namespace a PodMonitor is in, so a
// single monitor in the operator's namespace cannot reach gateways elsewhere.
// It exists while the chart enables it (PodMonitorInterval) and the gateway has
// spec.metrics.enabled. A monitor of that name the gateway does not own is never
// changed or deleted. A cluster without the PodMonitor kind is left alone.
func (r *Reconciler) ensurePodMonitor(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) error {
	pm := &unstructured.Unstructured{}
	pm.SetGroupVersionKind(podMonitorGVK)
	key := client.ObjectKey{Namespace: gw.Namespace, Name: podMonitorName(gw)}
	err := r.Get(ctx, key, pm)
	exists := err == nil
	if err != nil && !errors.IsNotFound(err) {
		if meta.IsNoMatchError(err) {
			if wantsPodMonitor(gw, r.PodMonitorInterval) {
				log.FromContext(ctx).Info("PodMonitor kind not installed; router metrics are not scraped")
			}
			return nil
		}
		return fmt.Errorf("get PodMonitor %s: %w", key, err)
	}

	if !wantsPodMonitor(gw, r.PodMonitorInterval) {
		if exists && podMonitorControlledBy(pm, gw) {
			if err := r.Delete(ctx, pm); err != nil && !errors.IsNotFound(err) {
				return fmt.Errorf("delete PodMonitor %s: %w", key, err)
			}
		}
		return nil
	}
	if exists && !podMonitorControlledBy(pm, gw) {
		return fmt.Errorf("PodMonitor %s exists and is not owned by this gateway; delete or rename it", key)
	}

	spec := map[string]any{
		"selector": map[string]any{"matchLabels": map[string]any{
			"vpc.rovs.ibm.com/managed-by": "networkgateway",
			"app":                         "vng-" + gw.Name,
		}},
		"podMetricsEndpoints": []any{map[string]any{"port": "metrics", "interval": r.PodMonitorInterval}},
	}
	if exists {
		if reflect.DeepEqual(pm.Object["spec"], spec) {
			return nil
		}
		pm.Object["spec"] = spec
		if err := r.Update(ctx, pm); err != nil {
			return fmt.Errorf("update PodMonitor %s: %w", key, err)
		}
		return nil
	}
	isTrue := true
	pm.SetNamespace(key.Namespace)
	pm.SetName(key.Name)
	pm.SetLabels(map[string]string{"vpc.rovs.ibm.com/managed-by": "networkgateway"})
	pm.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCNetworkGateway", Name: gw.Name, UID: gw.UID,
		Controller: &isTrue, BlockOwnerDeletion: &isTrue,
	}})
	pm.Object["spec"] = spec
	if err := r.Create(ctx, pm); err != nil {
		return fmt.Errorf("create PodMonitor %s: %w", key, err)
	}
	return nil
}
