package vpcsite

import (
	"fmt"
	"strings"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
)

const bothActivePrefix = "both sites are Active"

// regionOf returns the region of a VPC CRN (its sixth ":" field), or "" for
// any other CRN: only a VPC network is compared.
func regionOf(crn string) string {
	f := strings.Split(crn, ":")
	if len(f) < 10 || f[0] != "crn" || f[4] != "is" || f[8] != "vpc" {
		return ""
	}
	return f[5]
}

// zonalWarning returns the zonal DR line when the other site's network is in
// this site's region, or "" when they differ or a region is unknown.
func zonalWarning(ownRegion, peerNetworkCRN string) string {
	peer := regionOf(peerNetworkCRN)
	if ownRegion == "" || peer == "" || peer != ownRegion {
		return ""
	}
	return fmt.Sprintf("Zonal DR: both sites are in %s; a region loss takes out both sites", ownRegion)
}

// signal sets the warnings and metrics from this pass, and sends an event for
// each gateway that was Ready and is not now.
func (r *Reconciler) signal(p *pass) {
	s := &p.site.Status
	// The zonal line is kept when the peer could not be read this pass, and
	// dropped with the link.
	var warnings []string
	switch {
	case p.link == nil:
	case p.peerRead:
		if w := zonalWarning(r.Region, p.peerNetwork); w != "" {
			warnings = append(warnings, w)
		}
	default:
		for _, w := range p.old.Warnings {
			if strings.HasPrefix(w, "Zonal DR:") {
				warnings = append(warnings, w)
			}
		}
	}
	if p.demoted {
		warnings = append(warnings, "Demoted: "+p.demoteReason)
	}
	if w := backupWarning(s.Link); w != "" {
		warnings = append(warnings, w)
	}
	s.Warnings = append(warnings, ttlWarnings(p.site)...)
	if p.site.Spec.Name == r.SiteName {
		r.setGauges(p.site.Name, p.site.Spec.Name, s.State == "Active", s.Link.Healthy)
	}

	if !p.gwRead {
		return
	}
	now := map[string]v1alpha1.SiteGateway{}
	for _, g := range s.Gateways {
		now[g.Namespace+"/"+g.Name] = g
	}
	for _, g := range p.old.Gateways {
		key := g.Namespace + "/" + g.Name
		// A gateway held back by a Standby site is not ready on purpose.
		if cur, ok := now[key]; g.Ready && ok && !cur.Ready && cur.Held == "" {
			r.event(p, "Warning", "SiteReadinessLost", fmt.Sprintf("gateway %s is not ready: %s", key, p.gwMessages[key]))
		}
	}
}

// bothActiveEvent sends BothSitesActive once an epoch, when the site waits
// because both sites are Active.
func (r *Reconciler) bothActiveEvent(p *pass, msg string) {
	if !strings.HasPrefix(msg, bothActivePrefix) {
		return
	}
	name, epoch := p.site.Name, p.site.Spec.Epoch
	if sent, ok := r.bothActive.Load(name); ok && sent.(int64) == epoch {
		return
	}
	r.event(p, "Warning", "BothSitesActive", msg)
	p.after = append(p.after, func() { r.bothActive.Store(name, epoch) })
}

func bit(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// setGauges sets the site gauges under the site name, and remembers which name
// the object used, so a rename or a delete removes the old series.
func (r *Reconciler) setGauges(object, site string, active, healthy bool) {
	if old, ok := r.gaugeSites.Load(object); ok && old.(string) != site {
		r.dropGauges(object)
	}
	r.gaugeSites.Store(object, site)
	metrics.SiteState.WithLabelValues(site).Set(bit(active))
	metrics.SiteLinkHealthy.WithLabelValues(site).Set(bit(healthy))
}

// dropGauges removes the series an object set, after it was deleted or renamed.
func (r *Reconciler) dropGauges(object string) {
	if old, ok := r.gaugeSites.LoadAndDelete(object); ok {
		metrics.SiteState.DeleteLabelValues(old.(string))
		metrics.SiteLinkHealthy.DeleteLabelValues(old.(string))
	}
}
