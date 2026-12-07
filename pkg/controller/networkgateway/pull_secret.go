package networkgateway

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
)

// routerSAPullSecretWait bounds how long pod creation waits for OpenShift to
// add the internal-registry pull secret to a new router ServiceAccount. A
// cluster without the internal registry never adds one.
const routerSAPullSecretWait = 30 * time.Second

// routerSA reads the router ServiceAccount uncached. It returns nil when SCC
// management or the API reader is off, or the ServiceAccount does not exist.
func (r *Reconciler) routerSA(ctx context.Context, namespace string) (*corev1.ServiceAccount, error) {
	if r.SCCClusterRole == "" || r.APIReader == nil {
		return nil, nil
	}
	sa := &corev1.ServiceAccount{}
	if err := r.APIReader.Get(ctx, types.NamespacedName{Name: routerServiceAccount, Namespace: namespace}, sa); err != nil {
		if errors.IsNotFound(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("get ServiceAccount %s/%s: %w", namespace, routerServiceAccount, err)
	}
	return sa, nil
}

// awaitingPullSecret reports whether a router pod created now would miss the
// pull secret: admission copies the ServiceAccount's pull secrets into the pod
// once, at creation.
func awaitingPullSecret(sa *corev1.ServiceAccount) bool {
	return sa != nil && len(sa.ImagePullSecrets) == 0 &&
		time.Since(sa.CreationTimestamp.Time) < routerSAPullSecretWait
}

// missingPullSecret reports whether pod was admitted before its ServiceAccount
// had a pull secret. Such a pod cannot pull the router image and never
// recovers.
func missingPullSecret(pod *corev1.Pod, sa *corev1.ServiceAccount) bool {
	return sa != nil && pod.Spec.ServiceAccountName == routerServiceAccount &&
		len(sa.ImagePullSecrets) > 0 && len(pod.Spec.ImagePullSecrets) == 0
}
