package tenant

import (
	"context"
	"fmt"
	"sync"

	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// resource is a VPC resource an object in a tenant's namespace owns.
type resource struct {
	kind string
	id   string
	crn  func(ctx context.Context) (string, error)
}

// backfiller remembers which resources it has already dealt with, so each is
// looked at once per operator run.
type backfiller struct {
	mu   sync.Mutex
	done map[string]bool
}

func (b *backfiller) seen(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done[key] {
		return true
	}
	if b.done == nil {
		b.done = map[string]bool{}
	}
	return false
}

func (b *backfiller) mark(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done == nil {
		b.done = map[string]bool{}
	}
	b.done[key] = true
}

// resourcesOf lists the VPC resources the cluster made for an object. A
// floating IP or range the object adopted is not ours and is left out. The
// gateway's routing table is not listed: the VPC client reads no CRN for it, so
// it is tagged only when created.
func (r *Reconciler) resourcesOf(obj client.Object) []resource {
	vni := func(id string) resource {
		return resource{"VirtualNetworkInterface", id, func(ctx context.Context) (string, error) {
			v, err := r.VPC.GetVNI(ctx, id)
			if err != nil {
				return "", err
			}
			return v.CRN, nil
		}}
	}
	fip := func(id string) resource {
		return resource{"FloatingIP", id, func(ctx context.Context) (string, error) {
			f, err := r.VPC.GetFloatingIP(ctx, id)
			if err != nil {
				return "", err
			}
			return f.CRN, nil
		}}
	}
	var out []resource
	switch o := obj.(type) {
	case *v1alpha1.VirtualNetworkInterface:
		if o.Status.VNIID != "" {
			out = append(out, vni(o.Status.VNIID))
		}
	case *v1alpha1.FloatingIP:
		if o.Status.FIPID != "" && !o.Status.Adopted {
			out = append(out, fip(o.Status.FIPID))
		}
	case *v1alpha1.VPCNetworkGateway:
		if o.Status.UplinkVNIID != "" {
			out = append(out, vni(o.Status.UplinkVNIID))
		}
		if ha := o.Status.HighAvailability; ha != nil {
			for _, m := range ha.Members {
				// The active member's VNI is the flat one above.
				if m.UplinkVNIID != "" && m.UplinkVNIID != o.Status.UplinkVNIID {
					out = append(out, vni(m.UplinkVNIID))
				}
			}
		}
		if o.Status.FloatingIPID != "" && !o.Status.FloatingIPAdopted {
			out = append(out, fip(o.Status.FloatingIPID))
		}
		if id := o.Status.PublicAddressRangeID; id != "" && !o.Status.PublicAddressRangeAdopted {
			out = append(out, resource{"PublicAddressRange", id, func(ctx context.Context) (string, error) {
				p, err := r.VPC.GetPublicAddressRange(ctx, id)
				if err != nil {
					return "", err
				}
				return p.CRN, nil
			}})
		}
	}
	return out
}

// backfill puts the tenant's tag on the cluster's existing resources in the
// tenant's namespaces. It returns the resources it could not tag, as
// "<kind>/<id>: <reason>". A resource this cluster did not create is skipped
// without a mention. A resource that is tagged for another tenant is reported
// and not changed.
func (r *Reconciler) backfill(ctx context.Context, t *v1alpha1.Tenant, namespaces []string) ([]string, error) {
	if r.VPC == nil {
		return nil, nil
	}
	var untagged []string
	for _, ns := range namespaces {
		objs, err := r.objectsIn(ctx, ns)
		if err != nil {
			return nil, err
		}
		for _, obj := range objs {
			for _, res := range r.resourcesOf(obj) {
				key := t.Name + "|" + res.kind + "|" + res.id
				if r.tags.seen(key) {
					continue
				}
				if problem, final := r.tagOne(ctx, t, res); problem != "" {
					untagged = append(untagged, fmt.Sprintf("%s/%s: %s", res.kind, res.id, problem))
				} else if final {
					r.tags.mark(key)
				}
			}
		}
	}
	return untagged, nil
}

// tagOne tags one resource. It returns a problem to report, and whether the
// resource is settled and need not be looked at again this run.
func (r *Reconciler) tagOne(ctx context.Context, t *v1alpha1.Tenant, res resource) (problem string, settled bool) {
	crn, err := res.crn(ctx)
	if err != nil {
		return err.Error(), false
	}
	tags, err := r.VPC.ListAttachedTags(ctx, crn)
	if err != nil {
		return err.Error(), false
	}
	if !vpc.HasClusterTag(tags, r.ClusterID) {
		return "", true
	}
	owner, err := vpc.TenantOf(tags)
	if err != nil {
		return err.Error(), false
	}
	switch owner {
	case t.Name:
		return "", true
	case "":
		if err := r.VPC.AttachTags(ctx, crn, []string{vpc.TenantTag(t.Name)}); err != nil {
			return err.Error(), false
		}
		return "", true
	default:
		return fmt.Sprintf("tagged for tenant %q", owner), false
	}
}
