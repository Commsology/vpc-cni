package networkgateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// OVN-Kubernetes makes one logical switch port per (NAD, pod). A pod that
// attaches the uplink's NAD twice gets a random MAC and no port on the second
// interface, so nothing reaches the route VNI. The route VNI therefore attaches
// through a NAD of its own: a copy of the uplink NAD's network config with only
// netAttachDefName changed. The CUDN controller owns the uplink NAD; the
// gateway owns the copy.

const (
	routeNADManagedByLabel = "vpc.rovs.ibm.com/managed-by"
	routeNADManagedBy      = "networkgateway"
	routeNADGatewayAnno    = "vpc.rovs.ibm.com/gateway"
)

// uplinkNamespace is the namespace of the uplink network's NAD: spec.uplink.namespace,
// or the gateway's own when that is empty (the namespace Multus resolves it to).
func uplinkNamespace(gw *v1alpha1.VPCNetworkGateway) string {
	if gw.Spec.Uplink != nil && gw.Spec.Uplink.Namespace != "" {
		return gw.Spec.Uplink.Namespace
	}
	return gw.Namespace
}

// routeNADName is the name of the gateway's route NAD, in the uplink namespace.
// Gateways from several namespaces can share an uplink namespace, and joining
// namespace and name with "-" is ambiguous (x/a-b and x-a/b), so the name
// carries a hash of namespace/name; the gateway's name stays readable.
func routeNADName(gw *v1alpha1.VPCNetworkGateway) string {
	sum := sha256.Sum256([]byte(gw.Namespace + "/" + gw.Name))
	return fmt.Sprintf("vng-%s-%x-route", gw.Name, sum[:4])
}

func newNAD(ns, name string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(nadGVK)
	u.SetNamespace(ns)
	u.SetName(name)
	return u
}

// ownsRouteNAD reports whether nad is this gateway's route NAD.
func ownsRouteNAD(gw *v1alpha1.VPCNetworkGateway, nad *unstructured.Unstructured) bool {
	return nad.GetLabels()[routeNADManagedByLabel] == routeNADManagedBy &&
		nad.GetAnnotations()[routeNADGatewayAnno] == gw.Namespace+"/"+gw.Name
}

// ensureRouteNAD makes the gateway's route NAD match the uplink NAD's config. It
// returns false, with no error, while the uplink NAD does not exist yet.
func (r *Reconciler) ensureRouteNAD(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) (bool, error) {
	ns := uplinkNamespace(gw)
	up := newNAD(ns, gw.Spec.Uplink.Network)
	if err := r.Get(ctx, client.ObjectKeyFromObject(up), up); err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("read uplink NAD %s/%s: %w", ns, gw.Spec.Uplink.Network, err)
	}
	name := routeNADName(gw)
	config, err := routeNADConfig(up, ns, name)
	if err != nil {
		return false, err
	}

	nad := newNAD(ns, name)
	err = r.Get(ctx, client.ObjectKeyFromObject(nad), nad)
	switch {
	case errors.IsNotFound(err):
		nad.SetLabels(map[string]string{routeNADManagedByLabel: routeNADManagedBy})
		nad.SetAnnotations(map[string]string{routeNADGatewayAnno: gw.Namespace + "/" + gw.Name})
		if err := unstructured.SetNestedField(nad.Object, config, "spec", "config"); err != nil {
			return false, err
		}
		if ns == gw.Namespace {
			// Garbage collection as a backstop; the explicit delete is the rule.
			if err := controllerutil.SetControllerReference(gw, nad, r.Scheme); err != nil {
				return false, fmt.Errorf("own route NAD: %w", err)
			}
		}
		if err := r.Create(ctx, nad); err != nil {
			return false, fmt.Errorf("create route NAD %s/%s: %w", ns, name, err)
		}
		log.FromContext(ctx).Info("Created route NAD", "nad", ns+"/"+name)
		return true, nil
	case err != nil:
		return false, fmt.Errorf("read route NAD %s/%s: %w", ns, name, err)
	case !ownsRouteNAD(gw, nad):
		return false, fmt.Errorf("NetworkAttachmentDefinition %s/%s exists and is not this gateway's route NAD", ns, name)
	}
	have, _, _ := unstructured.NestedString(nad.Object, "spec", "config")
	if sameJSON(have, config) {
		return true, nil
	}
	if err := unstructured.SetNestedField(nad.Object, config, "spec", "config"); err != nil {
		return false, err
	}
	if err := r.Update(ctx, nad); err != nil {
		return false, fmt.Errorf("update route NAD %s/%s: %w", ns, name, err)
	}
	log.FromContext(ctx).Info("Updated route NAD to follow the uplink NAD", "nad", ns+"/"+name)
	return true, nil
}

// routeNADConfig is the uplink NAD's config with netAttachDefName set to the
// new NAD. It goes through JSON, not a text replace.
func routeNADConfig(up *unstructured.Unstructured, ns, name string) (string, error) {
	raw, _, _ := unstructured.NestedString(up.Object, "spec", "config")
	var cfg map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return "", fmt.Errorf("uplink NAD %s/%s has no JSON config: %w", up.GetNamespace(), up.GetName(), err)
	}
	cfg["netAttachDefName"] = ns + "/" + name
	out, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

func sameJSON(a, b string) bool {
	var x, y interface{}
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// deleteRouteNAD removes the gateway's route NAD if there is one. A NAD of that
// name that is not the gateway's is left alone.
func (r *Reconciler) deleteRouteNAD(ctx context.Context, gw *v1alpha1.VPCNetworkGateway) error {
	nad := newNAD(uplinkNamespace(gw), routeNADName(gw))
	if err := r.Get(ctx, client.ObjectKeyFromObject(nad), nad); err != nil {
		if errors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("read route NAD: %w", err)
	}
	if !ownsRouteNAD(gw, nad) {
		return nil
	}
	if err := r.Delete(ctx, nad); err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("delete route NAD %s/%s: %w", nad.GetNamespace(), nad.GetName(), err)
	}
	log.FromContext(ctx).Info("Deleted route NAD", "nad", nad.GetNamespace()+"/"+nad.GetName())
	return nil
}
