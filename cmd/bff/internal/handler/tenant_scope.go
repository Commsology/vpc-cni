package handler

import (
	"context"
	"errors"
	"sort"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/auth"
)

// scopedDyn is the dynamic client a tenant user gets. It keeps every call to the
// namespaces of the caller's tenants:
//
//   - a read in another namespace answers NotFound, as if the object did not exist;
//   - a write needs an admin role in the tenant that owns the namespace, and
//     answers Forbidden to a viewer and NotFound for another tenant's namespace;
//   - a list with no namespace lists each of the caller's namespaces in turn;
//   - nothing cluster-scoped, no watch, no bulk delete, no apply and no status
//     write is allowed: a tenant never writes status, because the quota count
//     is read from it.
type scopedDyn struct {
	base dynamic.Interface
	ts   []auth.TenantAccess
}

func newScopedDyn(base dynamic.Interface, ts []auth.TenantAccess) dynamic.Interface {
	return &scopedDyn{base: base, ts: ts}
}

func (s *scopedDyn) Resource(gvr schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	return &scopedRes{base: s.base.Resource(gvr), gvr: gvr, ts: s.ts}
}

type scopedRes struct {
	base dynamic.NamespaceableResourceInterface
	gvr  schema.GroupVersionResource
	ts   []auth.TenantAccess
}

func (r *scopedRes) Namespace(ns string) dynamic.ResourceInterface {
	if ns == "" {
		return &scopedAll{res: r}
	}
	return &scopedNS{res: r, ns: ns, base: r.base.Namespace(ns)}
}

var errTenantDenied = errors.New("a tenant user may not do this")

func (r *scopedRes) forbidden(name string) error {
	return apierrors.NewForbidden(r.gvr.GroupResource(), name, errTenantDenied)
}

// scopedAll serves the calls that name no namespace: only a list, and it is
// done namespace by namespace.
type scopedAll struct{ res *scopedRes }

func (a *scopedAll) List(ctx context.Context, opts metav1.ListOptions) (*unstructured.UnstructuredList, error) {
	seen := map[string]bool{}
	var nss []string
	for _, t := range a.res.ts {
		for _, ns := range t.Namespaces {
			if !seen[ns] {
				seen[ns] = true
				nss = append(nss, ns)
			}
		}
	}
	sort.Strings(nss)
	var out *unstructured.UnstructuredList
	for _, ns := range nss {
		l, err := a.res.base.Namespace(ns).List(ctx, opts)
		if err != nil {
			return nil, err
		}
		if out == nil {
			out = l
			out.Items = append([]unstructured.Unstructured(nil), l.Items...)
			out.SetResourceVersion("")
			out.SetContinue("")
			continue
		}
		out.Items = append(out.Items, l.Items...)
	}
	if out == nil {
		out = &unstructured.UnstructuredList{}
	}
	return out, nil
}

func (a *scopedAll) Get(_ context.Context, name string, _ metav1.GetOptions, _ ...string) (*unstructured.Unstructured, error) {
	return nil, a.res.forbidden(name)
}
func (a *scopedAll) Create(_ context.Context, o *unstructured.Unstructured, _ metav1.CreateOptions, _ ...string) (*unstructured.Unstructured, error) {
	return nil, a.res.forbidden(o.GetName())
}
func (a *scopedAll) Update(_ context.Context, o *unstructured.Unstructured, _ metav1.UpdateOptions, _ ...string) (*unstructured.Unstructured, error) {
	return nil, a.res.forbidden(o.GetName())
}
func (a *scopedAll) UpdateStatus(_ context.Context, o *unstructured.Unstructured, _ metav1.UpdateOptions) (*unstructured.Unstructured, error) {
	return nil, a.res.forbidden(o.GetName())
}
func (a *scopedAll) Delete(_ context.Context, name string, _ metav1.DeleteOptions, _ ...string) error {
	return a.res.forbidden(name)
}
func (a *scopedAll) DeleteCollection(context.Context, metav1.DeleteOptions, metav1.ListOptions) error {
	return a.res.forbidden("")
}
func (a *scopedAll) Watch(context.Context, metav1.ListOptions) (watch.Interface, error) {
	return nil, a.res.forbidden("")
}
func (a *scopedAll) Patch(_ context.Context, name string, _ types.PatchType, _ []byte, _ metav1.PatchOptions, _ ...string) (*unstructured.Unstructured, error) {
	return nil, a.res.forbidden(name)
}
func (a *scopedAll) Apply(_ context.Context, name string, _ *unstructured.Unstructured, _ metav1.ApplyOptions, _ ...string) (*unstructured.Unstructured, error) {
	return nil, a.res.forbidden(name)
}
func (a *scopedAll) ApplyStatus(_ context.Context, name string, _ *unstructured.Unstructured, _ metav1.ApplyOptions) (*unstructured.Unstructured, error) {
	return nil, a.res.forbidden(name)
}

// scopedRes also has to be a ResourceInterface for calls that skip Namespace().
func (r *scopedRes) List(ctx context.Context, opts metav1.ListOptions) (*unstructured.UnstructuredList, error) {
	return (&scopedAll{res: r}).List(ctx, opts)
}
func (r *scopedRes) Get(ctx context.Context, name string, o metav1.GetOptions, sub ...string) (*unstructured.Unstructured, error) {
	return (&scopedAll{res: r}).Get(ctx, name, o, sub...)
}
func (r *scopedRes) Create(ctx context.Context, obj *unstructured.Unstructured, o metav1.CreateOptions, sub ...string) (*unstructured.Unstructured, error) {
	return (&scopedAll{res: r}).Create(ctx, obj, o, sub...)
}
func (r *scopedRes) Update(ctx context.Context, obj *unstructured.Unstructured, o metav1.UpdateOptions, sub ...string) (*unstructured.Unstructured, error) {
	return (&scopedAll{res: r}).Update(ctx, obj, o, sub...)
}
func (r *scopedRes) UpdateStatus(ctx context.Context, obj *unstructured.Unstructured, o metav1.UpdateOptions) (*unstructured.Unstructured, error) {
	return (&scopedAll{res: r}).UpdateStatus(ctx, obj, o)
}
func (r *scopedRes) Delete(ctx context.Context, name string, o metav1.DeleteOptions, sub ...string) error {
	return (&scopedAll{res: r}).Delete(ctx, name, o, sub...)
}
func (r *scopedRes) DeleteCollection(ctx context.Context, o metav1.DeleteOptions, l metav1.ListOptions) error {
	return (&scopedAll{res: r}).DeleteCollection(ctx, o, l)
}
func (r *scopedRes) Watch(ctx context.Context, o metav1.ListOptions) (watch.Interface, error) {
	return (&scopedAll{res: r}).Watch(ctx, o)
}
func (r *scopedRes) Patch(ctx context.Context, name string, pt types.PatchType, d []byte, o metav1.PatchOptions, sub ...string) (*unstructured.Unstructured, error) {
	return (&scopedAll{res: r}).Patch(ctx, name, pt, d, o, sub...)
}
func (r *scopedRes) Apply(ctx context.Context, name string, obj *unstructured.Unstructured, o metav1.ApplyOptions, sub ...string) (*unstructured.Unstructured, error) {
	return (&scopedAll{res: r}).Apply(ctx, name, obj, o, sub...)
}
func (r *scopedRes) ApplyStatus(ctx context.Context, name string, obj *unstructured.Unstructured, o metav1.ApplyOptions) (*unstructured.Unstructured, error) {
	return (&scopedAll{res: r}).ApplyStatus(ctx, name, obj, o)
}

// scopedNS serves the calls that name a namespace.
type scopedNS struct {
	res  *scopedRes
	ns   string
	base dynamic.ResourceInterface
}

func (n *scopedNS) notFound(name string) error {
	return apierrors.NewNotFound(n.res.gvr.GroupResource(), name)
}

// readable is nil when the caller may read in the namespace.
func (n *scopedNS) readable(name string) error {
	if !auth.CanReadNamespace(n.res.ts, n.ns) {
		return n.notFound(name)
	}
	return nil
}

// writable is nil when the caller may write in the namespace.
func (n *scopedNS) writable(name string) error {
	if err := n.readable(name); err != nil {
		return err
	}
	if !auth.CanWriteInNamespace(n.res.ts, n.ns) {
		return apierrors.NewForbidden(n.res.gvr.GroupResource(), name, errors.New("viewers cannot change objects"))
	}
	return nil
}

func isSubresource(sub []string) bool { return len(sub) > 0 }

func (n *scopedNS) List(ctx context.Context, opts metav1.ListOptions) (*unstructured.UnstructuredList, error) {
	if err := n.readable(""); err != nil {
		return nil, err
	}
	return n.base.List(ctx, opts)
}
func (n *scopedNS) Get(ctx context.Context, name string, o metav1.GetOptions, sub ...string) (*unstructured.Unstructured, error) {
	if err := n.readable(name); err != nil {
		return nil, err
	}
	return n.base.Get(ctx, name, o, sub...)
}
func (n *scopedNS) Create(ctx context.Context, obj *unstructured.Unstructured, o metav1.CreateOptions, sub ...string) (*unstructured.Unstructured, error) {
	if err := n.writable(obj.GetName()); err != nil {
		return nil, err
	}
	if isSubresource(sub) {
		return nil, n.res.forbidden(obj.GetName())
	}
	return n.base.Create(ctx, obj, o)
}
func (n *scopedNS) Update(ctx context.Context, obj *unstructured.Unstructured, o metav1.UpdateOptions, sub ...string) (*unstructured.Unstructured, error) {
	if err := n.writable(obj.GetName()); err != nil {
		return nil, err
	}
	if isSubresource(sub) {
		return nil, n.res.forbidden(obj.GetName())
	}
	return n.base.Update(ctx, obj, o)
}
func (n *scopedNS) UpdateStatus(_ context.Context, obj *unstructured.Unstructured, _ metav1.UpdateOptions) (*unstructured.Unstructured, error) {
	if err := n.readable(obj.GetName()); err != nil {
		return nil, err
	}
	return nil, n.res.forbidden(obj.GetName())
}
func (n *scopedNS) Delete(ctx context.Context, name string, o metav1.DeleteOptions, sub ...string) error {
	if err := n.writable(name); err != nil {
		return err
	}
	if isSubresource(sub) {
		return n.res.forbidden(name)
	}
	return n.base.Delete(ctx, name, o)
}
func (n *scopedNS) DeleteCollection(context.Context, metav1.DeleteOptions, metav1.ListOptions) error {
	return n.res.forbidden("")
}
func (n *scopedNS) Watch(context.Context, metav1.ListOptions) (watch.Interface, error) {
	return nil, n.res.forbidden("")
}
func (n *scopedNS) Patch(ctx context.Context, name string, pt types.PatchType, d []byte, o metav1.PatchOptions, sub ...string) (*unstructured.Unstructured, error) {
	if err := n.writable(name); err != nil {
		return nil, err
	}
	if isSubresource(sub) {
		return nil, n.res.forbidden(name)
	}
	return n.base.Patch(ctx, name, pt, d, o)
}
func (n *scopedNS) Apply(_ context.Context, name string, _ *unstructured.Unstructured, _ metav1.ApplyOptions, _ ...string) (*unstructured.Unstructured, error) {
	return nil, n.res.forbidden(name)
}
func (n *scopedNS) ApplyStatus(_ context.Context, name string, _ *unstructured.Unstructured, _ metav1.ApplyOptions) (*unstructured.Unstructured, error) {
	return nil, n.res.forbidden(name)
}

// tenantUser reports whether the request is from a tenant user, who gets the
// narrowed answers. The gate sets the tenant list for them and for no one else.
func tenantUser(ctx context.Context) bool { return len(auth.TenantsFromContext(ctx)) > 0 }
