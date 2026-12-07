package cudn

import (
	"context"
	"fmt"
	"strconv"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/tenant"
)

const namespaceNameKey = "kubernetes.io/metadata.name"

// tenantRefusal checks a network that carries a tenant label against the
// tenant's limits and returns why it is refused, or "" when it may be made.
// A network without the label is the platform's and is never checked. The BFF
// checks the same limits when a tenant asks for a network; this is the
// authority, because a network is cluster-wide and can reach other teams.
func (r *Reconciler) tenantRefusal(ctx context.Context, cudn client.Object) (string, error) {
	name := cudn.GetLabels()[tenant.NetworkLabel]
	if name == "" {
		return "", nil
	}
	var tenants v1alpha1.TenantList
	if err := r.List(ctx, &tenants); err != nil {
		return "", fmt.Errorf("list tenants: %w", err)
	}
	owner, _ := tenant.Owners(tenants.Items)

	u, ok := cudn.(*unstructured.Unstructured)
	if !ok {
		return "", fmt.Errorf("network %s is not unstructured", cudn.GetName())
	}
	namespaces, err := namedNamespaces(u)
	if err != nil {
		return err.Error(), nil
	}
	var vlan int32
	if v := cudn.GetAnnotations()[annotations.VLANID]; v != "" {
		n, perr := strconv.ParseInt(v, 10, 32)
		if perr != nil {
			return fmt.Sprintf("network %s: VLAN %q is not a number", cudn.GetName(), v), nil
		}
		vlan = int32(n)
	}
	cidr := cudn.GetAnnotations()[annotations.CIDR]
	if cidr == "" {
		if subnets, _, _ := unstructured.NestedStringSlice(u.Object, "spec", "network", "layer2", "subnets"); len(subnets) > 0 {
			cidr = subnets[0]
		}
	}
	older, err := r.olderNetworks(ctx, u, name)
	if err != nil {
		return "", err
	}
	if err := tenant.CheckNetwork(tenants.Items, owner, tenant.NetworkRequest{
		Tenant: name, Name: cudn.GetName(), CIDR: cidr, VLAN: vlan, Namespaces: namespaces, Older: older,
	}); err != nil {
		return err.Error(), nil
	}
	return "", nil
}

// namedNamespaces reads the namespaces a network targets. A tenant network must
// select them by name; any other selector could reach namespaces of other teams.
func namedNamespaces(u *unstructured.Unstructured) ([]string, error) {
	sel, _, _ := unstructured.NestedMap(u.Object, "spec", "namespaceSelector")
	if len(sel) == 0 {
		return nil, nil
	}
	if _, has := sel["matchLabels"]; has || len(sel) != 1 {
		return nil, fmt.Errorf("network %s: a tenant network must select its namespaces by name, not by label", u.GetName())
	}
	exprs, _ := sel["matchExpressions"].([]interface{})
	if len(exprs) != 1 {
		return nil, fmt.Errorf("network %s: a tenant network must select its namespaces with one name expression", u.GetName())
	}
	e, _ := exprs[0].(map[string]interface{})
	if e["key"] != namespaceNameKey || e["operator"] != "In" {
		return nil, fmt.Errorf("network %s: a tenant network must select its namespaces by name, not by label", u.GetName())
	}
	var out []string
	vals, _ := e["values"].([]interface{})
	for _, v := range vals {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out, nil
}

// olderNetworks counts the tenant's networks made before this one (by creation
// time, then name). They keep their place when the quota is short.
func (r *Reconciler) olderNetworks(ctx context.Context, self *unstructured.Unstructured, tenantName string) (int32, error) {
	l := &unstructured.UnstructuredList{}
	l.SetGroupVersionKind(cudnGVK.GroupVersion().WithKind("ClusterUserDefinedNetworkList"))
	if err := r.List(ctx, l, client.MatchingLabels{tenant.NetworkLabel: tenantName}); err != nil {
		return 0, fmt.Errorf("list networks of tenant %s: %w", tenantName, err)
	}
	var n int32
	for i := range l.Items {
		o := &l.Items[i]
		if o.GetName() == self.GetName() || !o.GetDeletionTimestamp().IsZero() {
			continue
		}
		ot, st := o.GetCreationTimestamp(), self.GetCreationTimestamp()
		if ot.Before(&st) || (ot.Equal(&st) && o.GetName() < self.GetName()) {
			n++
		}
	}
	return n, nil
}
