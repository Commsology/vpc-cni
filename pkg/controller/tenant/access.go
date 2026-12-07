package tenant

import (
	"context"
	"fmt"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
)

// syncAccess makes the Roles, RoleBindings, ClusterRoles and ClusterRoleBindings
// that link a Tenant's members to the console, and removes the ones that are no
// longer wanted. It only ever touches objects that carry this tenant's access
// label: an object of the same name that the operator did not make is left alone
// and reported. The objects are owned by the Tenant, so deleting the Tenant
// removes them. It returns what it could not do, for the AccessReady condition.
func (r *Reconciler) syncAccess(ctx context.Context, t *v1alpha1.Tenant, owned []string) ([]string, error) {
	want, problems := tenant.AccessFor(t, owned)
	keep := map[string]bool{}

	for i := range want.Roles {
		o := &want.Roles[i]
		if err := controllerutil.SetOwnerReference(t, o, r.Scheme()); err != nil {
			return nil, err
		}
		keep["Role/"+o.Namespace+"/"+o.Name] = true
		p, err := r.ensure(ctx, o, &rbacv1.Role{}, func(have client.Object) bool {
			return equality.Semantic.DeepEqual(have.(*rbacv1.Role).Rules, o.Rules)
		}, func(have client.Object) { have.(*rbacv1.Role).Rules = o.Rules })
		if err != nil {
			return nil, err
		}
		problems = append(problems, p...)
	}
	for i := range want.Bindings {
		o := &want.Bindings[i]
		if err := controllerutil.SetOwnerReference(t, o, r.Scheme()); err != nil {
			return nil, err
		}
		keep["RoleBinding/"+o.Namespace+"/"+o.Name] = true
		p, err := r.ensure(ctx, o, &rbacv1.RoleBinding{}, func(have client.Object) bool {
			return equality.Semantic.DeepEqual(have.(*rbacv1.RoleBinding).Subjects, o.Subjects)
		}, func(have client.Object) { have.(*rbacv1.RoleBinding).Subjects = o.Subjects })
		if err != nil {
			return nil, err
		}
		problems = append(problems, p...)
	}
	for i := range want.ClusterRoles {
		o := &want.ClusterRoles[i]
		if err := controllerutil.SetOwnerReference(t, o, r.Scheme()); err != nil {
			return nil, err
		}
		keep["ClusterRole//"+o.Name] = true
		p, err := r.ensure(ctx, o, &rbacv1.ClusterRole{}, func(have client.Object) bool {
			return equality.Semantic.DeepEqual(have.(*rbacv1.ClusterRole).Rules, o.Rules)
		}, func(have client.Object) { have.(*rbacv1.ClusterRole).Rules = o.Rules })
		if err != nil {
			return nil, err
		}
		problems = append(problems, p...)
	}
	for i := range want.ClusterBindings {
		o := &want.ClusterBindings[i]
		if err := controllerutil.SetOwnerReference(t, o, r.Scheme()); err != nil {
			return nil, err
		}
		keep["ClusterRoleBinding//"+o.Name] = true
		p, err := r.ensure(ctx, o, &rbacv1.ClusterRoleBinding{}, func(have client.Object) bool {
			return equality.Semantic.DeepEqual(have.(*rbacv1.ClusterRoleBinding).Subjects, o.Subjects)
		}, func(have client.Object) { have.(*rbacv1.ClusterRoleBinding).Subjects = o.Subjects })
		if err != nil {
			return nil, err
		}
		problems = append(problems, p...)
	}

	if err := r.pruneAccess(ctx, t.Name, keep); err != nil {
		return nil, err
	}
	return problems, nil
}

// ensure creates desired, or brings an existing copy that this tenant made into
// line. An existing object without this tenant's label is not touched.
func (r *Reconciler) ensure(ctx context.Context, desired client.Object, have client.Object, same func(client.Object) bool, apply func(client.Object)) ([]string, error) {
	key := client.ObjectKeyFromObject(desired)
	err := r.Get(ctx, key, have)
	if apierrors.IsNotFound(err) {
		if err := r.Create(ctx, desired); err != nil {
			return nil, fmt.Errorf("create %s: %w", key, err)
		}
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", key, err)
	}
	if have.GetLabels()[tenant.AccessLabel] != desired.GetLabels()[tenant.AccessLabel] {
		return []string{fmt.Sprintf("%s already exists and was not made for this tenant", key)}, nil
	}
	if same(have) {
		return nil, nil
	}
	apply(have)
	if err := r.Update(ctx, have); err != nil {
		return nil, fmt.Errorf("update %s: %w", key, err)
	}
	return nil, nil
}

// pruneAccess deletes this tenant's access objects that are not in keep.
func (r *Reconciler) pruneAccess(ctx context.Context, tenantName string, keep map[string]bool) error {
	sel := client.MatchingLabels{tenant.AccessLabel: tenantName}
	del := func(kind string, obj client.Object) error {
		if keep[kind+"/"+obj.GetNamespace()+"/"+obj.GetName()] {
			return nil
		}
		if err := r.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("delete %s %s: %w", kind, client.ObjectKeyFromObject(obj), err)
		}
		return nil
	}
	var roles rbacv1.RoleList
	var bindings rbacv1.RoleBindingList
	var croles rbacv1.ClusterRoleList
	var cbindings rbacv1.ClusterRoleBindingList
	for _, l := range []runtime.Object{&roles, &bindings, &croles, &cbindings} {
		if err := r.List(ctx, l.(client.ObjectList), sel); err != nil {
			return fmt.Errorf("list access objects: %w", err)
		}
	}
	for i := range roles.Items {
		if err := del("Role", &roles.Items[i]); err != nil {
			return err
		}
	}
	for i := range bindings.Items {
		if err := del("RoleBinding", &bindings.Items[i]); err != nil {
			return err
		}
	}
	for i := range croles.Items {
		if err := del("ClusterRole", &croles.Items[i]); err != nil {
			return err
		}
	}
	for i := range cbindings.Items {
		if err := del("ClusterRoleBinding", &cbindings.Items[i]); err != nil {
			return err
		}
	}
	return nil
}
