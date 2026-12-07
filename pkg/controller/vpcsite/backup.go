package vpcsite

import (
	"context"
	"fmt"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// readBackup reads the VPN connections the link names. It only reports: a
// read that fails leaves the site as it was and says so in the status.
func (r *Reconciler) readBackup(ctx context.Context, p *pass) {
	st := &p.site.Status.Link
	if p.link == nil || len(p.link.VPNConnectionIDs) == 0 {
		st.Backup = nil
		return
	}
	b := &v1alpha1.SiteBackupStatus{}
	st.Backup = b
	if r.VPN == nil {
		b.Message = "the operator has no VPN client"
		return
	}
	gws, err := r.VPN.ListVPNGateways(ctx)
	if err != nil {
		b.Message = fmt.Sprintf("read the VPN gateways: %v", err)
		return
	}
	found := map[string]vpc.VPNConnection{}
	for _, g := range gws {
		conns, err := r.VPN.ListVPNConnections(ctx, g.ID)
		if err != nil {
			b.Message = fmt.Sprintf("read the connections of VPN gateway %s: %v", g.ID, err)
			return
		}
		for _, c := range conns {
			found[c.ID] = c
		}
	}
	b.Up = true
	for _, id := range p.link.VPNConnectionIDs {
		c, ok := found[id]
		status := "missing"
		if ok {
			status = c.Status
		}
		if status != "up" {
			b.Up = false
		}
		b.Connections = append(b.Connections, v1alpha1.SiteBackupConnection{ID: id, Status: status})
	}
}

// backupWarning says what the backup means while the Transit Gateway link is
// down, or "" when the link is healthy or no backup is named.
func backupWarning(link v1alpha1.SiteLinkStatus) string {
	if link.Healthy || link.Backup == nil {
		return ""
	}
	if link.Backup.Up {
		return "The Transit Gateway link is down; the VPN backup is up"
	}
	return "The Transit Gateway link is down and the VPN backup is not up"
}
