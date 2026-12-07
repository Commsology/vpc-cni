package networkgateway

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// deleteLegacySCCRoleBinding removes the routerSCCRoleBinding an earlier
// operator version created in namespace. Delete by name needs no read rights,
// so the operator's role grants only a named delete.
func deleteLegacySCCRoleBinding(ctx context.Context, c client.Writer, namespace string) error {
	stale := &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: routerSCCRoleBinding, Namespace: namespace}}
	if err := c.Delete(ctx, stale); err != nil && !errors.IsNotFound(err) {
		return fmt.Errorf("delete stale RoleBinding %s/%s: %w", namespace, routerSCCRoleBinding, err)
	}
	return nil
}

// SweepLegacySCCRoleBindings removes the legacy SCC RoleBinding from every
// namespace. The per-gateway cleanup misses namespaces whose gateway is gone,
// so the operator runs this once at startup. reader must be uncached (the
// manager's API reader): a cached list would start a namespace watch.
func SweepLegacySCCRoleBindings(ctx context.Context, reader client.Reader, c client.Writer) error {
	namespaces := &corev1.NamespaceList{}
	if err := reader.List(ctx, namespaces); err != nil {
		return fmt.Errorf("list namespaces: %w", err)
	}
	var errs []error
	for _, ns := range namespaces.Items {
		if err := deleteLegacySCCRoleBinding(ctx, c, ns.Name); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%d of %d namespaces failed, first: %w", len(errs), len(namespaces.Items), errs[0])
	}
	return nil
}

// SweepLegacySCCRoleBindingsWithRetry runs the sweep until it succeeds or the
// backoff runs out, and returns the last sweep error in that case.
func SweepLegacySCCRoleBindingsWithRetry(ctx context.Context, reader client.Reader, c client.Writer, backoff wait.Backoff) error {
	var last error
	err := wait.ExponentialBackoffWithContext(ctx, backoff, func(ctx context.Context) (bool, error) {
		last = SweepLegacySCCRoleBindings(ctx, reader, c)
		return last == nil, nil
	})
	if last != nil {
		return last
	}
	return err
}
