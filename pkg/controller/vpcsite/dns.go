package vpcsite

import (
	"context"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/cis"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const defaultTTL = 60

func ttlOf(rec v1alpha1.SiteDNSRecord) int64 {
	if rec.TTL == 0 {
		return defaultTTL
	}
	return rec.TTL
}

// target is one record's address at this site, or why it cannot be written
// yet (wait) or at all (block).
type target struct {
	addr, wait, block string
}

const gatewaysWait = "waiting for the gateways to go live before DNS"

// dnsTargets resolves each record's target: the address as written, or the
// gateway's floating IP. A record on a gateway waits for that gateway to go
// live; a record with an address waits for every gateway, since any of them
// may carry it.
func (r *Reconciler) dnsTargets(ctx context.Context, site *v1alpha1.VPCSite) ([]target, error) {
	live := map[string]bool{}
	for _, g := range site.Status.Gateways {
		live[g.Namespace+"/"+g.Name] = g.Ready && g.Held == ""
	}
	out := make([]target, 0, len(site.Spec.DNS.Records))
	for _, rec := range site.Spec.DNS.Records {
		if rec.Gateway == nil {
			t := target{addr: rec.Address}
			if !gatewaysLive(&site.Status) {
				t.wait = gatewaysWait
			}
			out = append(out, t)
			continue
		}
		key := rec.Gateway.Namespace + "/" + rec.Gateway.Name
		gw := &v1alpha1.VPCNetworkGateway{}
		if err := r.Get(ctx, types.NamespacedName{Namespace: rec.Gateway.Namespace, Name: rec.Gateway.Name}, gw); err != nil {
			if apierrors.IsNotFound(err) {
				out = append(out, target{wait: fmt.Sprintf("gateway %s not found", key)})
				continue
			}
			return nil, fmt.Errorf("read gateway %s: %w", key, err)
		}
		t := target{addr: gw.Status.FloatingIP}
		switch {
		case t.addr == "" && !wantsFloatingIP(gw):
			t.block = fmt.Sprintf("DNS record %s points at gateway %s, which never gets a floating IP; enable spec.uplink.floatingIP on it or give the record an address", rec.Name, key)
		case !live[key]:
			t.wait = gatewaysWait
		case t.addr == "":
			t.wait = fmt.Sprintf("gateway %s has no floating IP yet", key)
		}
		out = append(out, t)
	}
	return out, nil
}

func wantsFloatingIP(gw *v1alpha1.VPCNetworkGateway) bool {
	u := gw.Spec.Uplink
	return u != nil && u.FloatingIP != nil && u.FloatingIP.Enabled
}

// publicAddresses lists each record with this site's target, not yet applied.
func publicAddresses(site *v1alpha1.VPCSite, targets []target) []v1alpha1.SitePublicAddress {
	out := make([]v1alpha1.SitePublicAddress, len(site.Spec.DNS.Records))
	for i, rec := range site.Spec.DNS.Records {
		out[i] = v1alpha1.SitePublicAddress{Name: rec.Name, Type: rec.Type}
		if i < len(targets) {
			out[i].Address = targets[i].addr
		}
	}
	return out
}

// standbyAddresses reports a Standby site's targets. It makes no CIS call: the
// site that becomes Active writes its own addresses.
func (r *Reconciler) standbyAddresses(ctx context.Context, p *pass) {
	targets, err := r.dnsTargets(ctx, p.site)
	if err != nil {
		targets = nil
	}
	p.site.Status.PublicAddresses = publicAddresses(p.site, targets)
}

// dns points each record that is ready at this site. done is true when every
// record points here; otherwise msg says what the site waits for, or what
// blocks it.
func (r *Reconciler) dns(ctx context.Context, p *pass) (done bool, msg string, block bool) {
	d := p.site.Spec.DNS
	targets, err := r.dnsTargets(ctx, p.site)
	if err != nil {
		p.err = err
		return false, err.Error(), false
	}
	p.site.Status.PublicAddresses = publicAddresses(p.site, targets)
	wait, ready := "", 0
	for _, t := range targets {
		switch {
		case t.block != "":
			return false, t.block, true
		case t.wait == "":
			ready++
		case wait == "":
			wait = t.wait
		}
	}
	if ready == 0 {
		return false, wait, false
	}
	tags, err := r.Tags.ListAttachedTags(ctx, d.CISInstanceCRN)
	if err != nil {
		p.err = err
		return false, fmt.Sprintf("read the tags of CIS instance %s: %v", d.CISInstanceCRN, err), vpc.IsClientError(err)
	}
	if !vpc.HasClusterTag(tags, r.ClusterID) {
		return false, fmt.Sprintf("CIS instance %s does not carry the tag %s", d.CISInstanceCRN, vpc.ClusterTag(r.ClusterID)), true
	}
	for i, rec := range d.Records {
		if targets[i].wait != "" {
			continue
		}
		addr := targets[i].addr
		found, err := r.CIS.ListDNSRecords(ctx, d.CISInstanceCRN, d.ZoneID, normName(rec.Name), rec.Type)
		if err != nil {
			return false, fmt.Sprintf("read DNS record %s (%s): %v", rec.Name, rec.Type, err), !cis.IsTransient(err)
		}
		switch {
		case len(found) == 0:
			return false, fmt.Sprintf("DNS record %s (%s) is not in zone %s; create it once by hand", rec.Name, rec.Type, d.ZoneID), true
		case len(found) > 1:
			return false, fmt.Sprintf("DNS record %s (%s) matches %d records; keep one", rec.Name, rec.Type, len(found)), true
		}
		cur := found[0]
		// A proxied record keeps its proxy and the TTL CIS chose for it.
		ttl := ttlOf(rec)
		if cur.Proxied {
			ttl = cur.TTL
		}
		if normName(cur.Content) != normName(addr) || cur.TTL != ttl {
			want := cis.Record{ID: cur.ID, Name: cur.Name, Type: rec.Type, Content: addr, TTL: ttl, Proxied: cur.Proxied}
			if _, err := r.CIS.UpdateDNSRecord(ctx, d.CISInstanceCRN, d.ZoneID, want); err != nil {
				return false, fmt.Sprintf("update DNS record %s (%s): %v", rec.Name, rec.Type, err), !cis.IsTransient(err)
			}
			if overwritten(p, i, cur.Content, addr) {
				r.eventNow(p, "Warning", "PublicNameOverwritten", fmt.Sprintf("DNS record %s was changed to %s outside this site and is set back to %s; if the other site is Active too, set one site Standby", rec.Name, cur.Content, addr))
			} else {
				r.eventNow(p, "Normal", "PublicNameMoved", fmt.Sprintf("DNS record %s now points at %s", rec.Name, addr))
			}
		}
		p.site.Status.PublicAddresses[i].Applied = true
	}
	return wait == "", wait, false
}

// overwritten is true when this site already pointed record i at addr in this
// epoch, and the record now holds something else: another writer, which may
// be the other site set Active too.
func overwritten(p *pass, i int, content, addr string) bool {
	old := p.old
	return old.State == "Active" && old.Epoch == p.site.Spec.Epoch && i < len(old.PublicAddresses) &&
		old.PublicAddresses[i].Applied && normName(old.PublicAddresses[i].Address) == normName(addr) &&
		normName(content) != normName(addr)
}

// normName compares DNS names the way DNS does: case does not count, and a
// trailing dot names the same record.
func normName(s string) string {
	return strings.TrimSuffix(strings.ToLower(s), ".")
}

// ttlWarnings lists each record whose TTL is long enough to slow a failover.
func ttlWarnings(site *v1alpha1.VPCSite) []string {
	if site.Spec.DNS == nil {
		return nil
	}
	var out []string
	for _, rec := range site.Spec.DNS.Records {
		if t := ttlOf(rec); t > 300 {
			out = append(out, fmt.Sprintf("DNS record %s has a TTL of %d s; clients may keep the old address that long", rec.Name, t))
		}
	}
	return out
}
