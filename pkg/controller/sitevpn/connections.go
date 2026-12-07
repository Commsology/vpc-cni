package sitevpn

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// waiting is an error that is not a failure: the connection waits for
// something the admin must supply, and says so in its status.
type waiting string

func (e waiting) Error() string { return string(e) }

// objectKey is the part of a connection or route name that belongs to one
// VPCSiteVPN. Every name this object generates starts with the same prefix, so
// what it owns can be told from what another object owns on a shared gateway.
func (r *Reconciler) objectKey(vpn *v1alpha1.VPCSiteVPN) string {
	sum := sha256.Sum256([]byte(vpn.Namespace + "/" + vpn.Name))
	return hex.EncodeToString(sum[:])[:nameHashLen]
}

// ownedPrefix is the head of every name of the given kind ("vpnc" or "vpnr")
// that this VPCSiteVPN generates.
func (r *Reconciler) ownedPrefix(kind string, vpn *v1alpha1.VPCSiteVPN) string {
	return vpc.NamePrefix(r.ClusterID) + kind + "-" + r.objectKey(vpn) + "-"
}

// ownedName is <ownedPrefix><connection>-<hash>. The connection part is cut to
// fit VPC's name limit; the hash keeps cut names apart.
func (r *Reconciler) ownedName(kind string, vpn *v1alpha1.VPCSiteVPN, conn, extra string) string {
	head := r.ownedPrefix(kind, vpn)
	sum := sha256.Sum256([]byte(vpn.Namespace + "/" + vpn.Name + "/" + conn + "/" + extra))
	suffix := "-" + hex.EncodeToString(sum[:])[:nameHashLen]
	mid := vpc.NameSegment(conn)
	if room := vpcNameMax - len(head) - len(suffix); len(mid) > room {
		mid = strings.TrimRight(mid[:room], "-")
	}
	return head + mid + suffix
}

// connectionName is the name of a connection of this VPCSiteVPN.
func (r *Reconciler) connectionName(vpn *v1alpha1.VPCSiteVPN, conn string) string {
	return r.ownedName("vpnc", vpn, conn, "")
}

// routeName is the name of the route to one peer network of a connection.
func (r *Reconciler) routeName(vpn *v1alpha1.VPCSiteVPN, conn, dest string) string {
	return r.ownedName("vpnr", vpn, conn, dest)
}

func isEnabled(c v1alpha1.VPNConnectionSpec) bool { return c.Enabled == nil || *c.Enabled }

// ensureConnections makes the VPN connections match the spec and records their
// state in vpn.Status.Connections. A connection whose Secret is missing waits;
// the others go on.
func (r *Reconciler) ensureConnections(ctx context.Context, vpn *v1alpha1.VPCSiteVPN, gw *vpc.VPNGateway) error {
	existing, err := r.VPC.ListVPNConnections(ctx, gw.ID)
	if err != nil {
		return err
	}
	byName := make(map[string]*vpc.VPNConnection, len(existing))
	for i := range existing {
		byName[existing[i].Name] = &existing[i]
	}
	prev := make(map[string]v1alpha1.VPNConnectionStatus, len(vpn.Status.Connections))
	for _, s := range vpn.Status.Connections {
		prev[s.Name] = s
	}

	out := make([]v1alpha1.VPNConnectionStatus, 0, len(vpn.Spec.Connections))
	for _, c := range vpn.Spec.Connections {
		cur := byName[r.connectionName(vpn, c.Name)]
		if cur != nil && connectionDiffers(vpn.Spec, c, cur) {
			// Routes name the connection as next hop, so they go first.
			if err := r.deleteRoutesOf(ctx, vpn, c); err != nil {
				return err
			}
			if err := r.VPC.DeleteVPNConnection(ctx, gw.ID, cur.ID); err != nil {
				return err
			}
			cur = nil
		}

		st := v1alpha1.VPNConnectionStatus{Name: c.Name}
		if cur != nil {
			note, err := r.syncKey(ctx, vpn, gw, c, cur)
			if err != nil {
				return err
			}
			st.Message = note
		}
		if cur == nil {
			psk, err := r.readPSK(ctx, vpn.Namespace, c.PSKRef)
			if w, ok := err.(waiting); ok {
				st.State, st.Message = "Down", string(w)
				out = append(out, r.settle(vpn, prev[c.Name], st))
				continue
			}
			if err != nil {
				return err
			}
			cur, err = r.VPC.CreateVPNConnection(ctx, gw.ID, vpc.CreateVPNConnectionOptions{
				Name:         r.connectionName(vpn, c.Name),
				Mode:         vpn.Spec.Mode,
				PeerAddress:  c.PeerAddress,
				PSK:          psk,
				AdminStateUp: isEnabled(c),
				LocalCIDRs:   vpn.Spec.LocalNetworks,
				PeerCIDRs:    c.PeerNetworks,
			})
			if err != nil {
				// One refused connection waits alone; the others go on.
				st.State = "Down"
				st.Message = "VPC refused the connection: " + strings.ReplaceAll(err.Error(), psk, "***")
				out = append(out, r.settle(vpn, prev[c.Name], st))
				continue
			}
		}
		if cur.AdminStateUp != isEnabled(c) {
			updated, err := r.VPC.SetVPNConnectionAdminState(ctx, gw.ID, cur.ID, isEnabled(c))
			if err != nil {
				st.ID, st.State = cur.ID, "Down"
				st.Message = "VPC refused the change: " + err.Error()
				out = append(out, r.settle(vpn, prev[c.Name], st))
				continue
			}
			if updated != nil {
				cur = updated
			}
		}

		st.ID = cur.ID
		st.State = connectionState(isEnabled(c), cur.Status)
		out = append(out, r.settle(vpn, prev[c.Name], st))
	}
	vpn.Status.Connections = out
	return nil
}

// syncKey sends the Secret's key to VPC when it differs from the one the
// connection holds. A Secret that cannot be read, or a connection whose key VPC
// did not report, is left as it is. The returned note is a refusal to show in
// status; it never carries the key.
func (r *Reconciler) syncKey(ctx context.Context, vpn *v1alpha1.VPCSiteVPN, gw *vpc.VPNGateway, c v1alpha1.VPNConnectionSpec, cur *vpc.VPNConnection) (string, error) {
	psk, err := r.readPSK(ctx, vpn.Namespace, c.PSKRef)
	if _, ok := err.(waiting); ok {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if cur.PSK == "" || psk == cur.PSK {
		return "", nil
	}
	if _, err := r.VPC.SetVPNConnectionPSK(ctx, gw.ID, cur.ID, psk); err != nil {
		return "VPC refused the key change: " + strings.ReplaceAll(err.Error(), psk, "***"), nil
	}
	r.event(vpn, corev1.EventTypeNormal, "KeyChanged", fmt.Sprintf("connection %q has a new key", c.Name))
	return "", nil
}

// settle keeps Since while the state is unchanged, stamps it when it changes,
// and raises an event for a connection that goes Up or Down.
func (r *Reconciler) settle(vpn *v1alpha1.VPCSiteVPN, was, now v1alpha1.VPNConnectionStatus) v1alpha1.VPNConnectionStatus {
	if was.State == now.State {
		now.Since = was.Since
		return now
	}
	t := metav1.Now()
	now.Since = &t
	if was.State != "" {
		switch now.State {
		case "Up":
			r.event(vpn, corev1.EventTypeNormal, "ConnectionUp", fmt.Sprintf("connection %q is up", now.Name))
		case "Down":
			r.event(vpn, corev1.EventTypeWarning, "ConnectionDown", fmt.Sprintf("connection %q is down", now.Name))
		}
	}
	return now
}

func (r *Reconciler) event(vpn *v1alpha1.VPCSiteVPN, kind, reason, msg string) {
	if r.Recorder != nil {
		r.Recorder.Event(vpn, kind, reason, msg)
	}
}

// connectionState maps the VPC connection status to ours.
func connectionState(enabled bool, status string) string {
	switch {
	case !enabled:
		return "Disabled"
	case status == "up":
		return "Up"
	case status == "down":
		return "Down"
	}
	return "Connecting"
}

// connectionDiffers says whether a connection must be replaced: VPC cannot
// change its peer, and in policy mode its CIDR lists, in place.
func connectionDiffers(spec v1alpha1.VPCSiteVPNSpec, c v1alpha1.VPNConnectionSpec, cur *vpc.VPNConnection) bool {
	if cur.PeerAddress != c.PeerAddress {
		return true
	}
	return spec.Mode == "policy" && (!sameSet(cur.LocalCIDRs, spec.LocalNetworks) || !sameSet(cur.PeerCIDRs, c.PeerNetworks))
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// readPSK reads the pre-shared key. A missing Secret or key is waiting, not
// failure, and so is no ref at all. Only a Secret that carries the opt-in
// label is used: the spec names the Secret, and without the label it could
// name any Secret in the namespace.
func (r *Reconciler) readPSK(ctx context.Context, namespace string, ref *v1alpha1.SecretKeyRef) (string, error) {
	if ref == nil {
		return "", waiting("no pskRef set")
	}
	secret := &corev1.Secret{}
	err := r.secretReader().Get(ctx, types.NamespacedName{Namespace: namespace, Name: ref.Name}, secret)
	if apierrors.IsNotFound(err) {
		return "", waiting(fmt.Sprintf("waiting for Secret %q", ref.Name))
	}
	if err != nil {
		return "", err
	}
	if secret.Labels[annotations.PSKSecretLabel] != "true" {
		return "", waiting(fmt.Sprintf("Secret %q must carry the label %s=true before it can be used as a key", ref.Name, annotations.PSKSecretLabel))
	}
	psk := secret.Data[ref.Key]
	if len(psk) == 0 {
		return "", waiting(fmt.Sprintf("waiting for key %q in Secret %q", ref.Key, ref.Name))
	}
	return string(psk), nil
}

// routingTableID is the table the admin named, or the VPC's default one.
func (r *Reconciler) routingTableID(ctx context.Context, vpn *v1alpha1.VPCSiteVPN) (string, error) {
	if vpn.Spec.RoutingTableID != "" {
		return vpn.Spec.RoutingTableID, nil
	}
	tables, err := r.VPC.ListRoutingTables(ctx, r.VPCID)
	if err != nil {
		return "", err
	}
	for _, t := range tables {
		if t.IsDefault {
			return t.ID, nil
		}
	}
	return "", fmt.Errorf("no default routing table found for VPC %s", r.VPCID)
}

// ensureRoutes makes one egress route per peer network of each enabled, existing
// connection, with the connection as next hop. It returns the IDs of the routes
// that should exist. A route of a disabled or gone connection is deleted. In
// policy mode the VPN makes its own routes and this does nothing.
func (r *Reconciler) ensureRoutes(ctx context.Context, vpn *v1alpha1.VPCSiteVPN, gw *vpc.VPNGateway, conns []vpc.VPNConnection) ([]string, error) {
	if vpn.Spec.Mode != "route" {
		return nil, nil
	}
	table, err := r.routingTableID(ctx, vpn)
	if err != nil {
		return nil, err
	}
	routes, err := r.VPC.ListRoutes(ctx, r.VPCID, table)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]vpc.Route, len(routes))
	for _, rt := range routes {
		byName[rt.Name] = rt
	}
	connID := make(map[string]string, len(conns))
	for _, c := range conns {
		connID[c.Name] = c.ID
	}

	desired := map[string]bool{}
	var ids []string
	for _, c := range vpn.Spec.Connections {
		id := connID[r.connectionName(vpn, c.Name)]
		if id == "" || !isEnabled(c) {
			continue
		}
		for _, dest := range c.PeerNetworks {
			name := r.routeName(vpn, c.Name, dest)
			desired[name] = true
			if rt, ok := byName[name]; ok {
				ids = append(ids, rt.ID)
				continue
			}
			rt, err := r.VPC.CreateRoute(ctx, r.VPCID, table, vpc.CreateRouteOptions{
				Name:                   name,
				Destination:            dest,
				Action:                 "deliver",
				NextHopVPNConnectionID: id,
				Zone:                   gw.Zone,
				ClusterID:              r.ClusterID,
				OwnerKind:              ownerKind,
				OwnerName:              vpn.Namespace + "/" + vpn.Name,
			})
			if err != nil {
				return nil, err
			}
			ids = append(ids, rt.ID)
		}
	}

	for _, rt := range r.ownedRoutes(vpn, routes) {
		if desired[rt.Name] {
			continue
		}
		if err := r.VPC.DeleteRoute(ctx, r.VPCID, table, rt.ID); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

// ownedRoutes returns the routes in a table that this VPCSiteVPN made: every
// route that carries its name prefix, and any it recorded by ID. Routes of a
// connection that left the spec are found by the prefix, so they never block
// that connection's delete.
func (r *Reconciler) ownedRoutes(vpn *v1alpha1.VPCSiteVPN, routes []vpc.Route) []vpc.Route {
	prefix := r.ownedPrefix("vpnr", vpn)
	var out []vpc.Route
	for _, rt := range routes {
		if (strings.HasPrefix(rt.Name, prefix) || slices.Contains(vpn.Status.RouteIDs, rt.ID)) && vpc.HasGeneratedName(rt.Name, r.ClusterID) {
			out = append(out, rt)
		}
	}
	return out
}

// deleteRoutesOf deletes the routes a connection owns, before the connection
// itself goes: VPC refuses to delete a next hop that a route still uses.
func (r *Reconciler) deleteRoutesOf(ctx context.Context, vpn *v1alpha1.VPCSiteVPN, c v1alpha1.VPNConnectionSpec) error {
	if vpn.Spec.Mode != "route" {
		return nil
	}
	table, err := r.routingTableID(ctx, vpn)
	if err != nil {
		return err
	}
	routes, err := r.VPC.ListRoutes(ctx, r.VPCID, table)
	if err != nil {
		return err
	}
	for _, rt := range routes {
		for _, dest := range c.PeerNetworks {
			if rt.Name == r.routeName(vpn, c.Name, dest) {
				if err := r.VPC.DeleteRoute(ctx, r.VPCID, table, rt.ID); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// pruneConnections deletes a connection this operator made that the spec no
// longer lists. It runs after ensureRoutes, which has taken the connection's
// routes away. A connection without a generated name is never touched.
func (r *Reconciler) pruneConnections(ctx context.Context, vpn *v1alpha1.VPCSiteVPN, gw *vpc.VPNGateway, conns []vpc.VPNConnection) error {
	wanted := make(map[string]bool, len(vpn.Spec.Connections))
	for _, c := range vpn.Spec.Connections {
		wanted[r.connectionName(vpn, c.Name)] = true
	}
	for _, c := range conns {
		if wanted[c.Name] || !r.ownsConnection(vpn, c.Name) {
			continue
		}
		if err := r.VPC.DeleteVPNConnection(ctx, gw.ID, c.ID); err != nil {
			return err
		}
	}
	return nil
}

// ownsConnection says whether a connection name was generated by this
// VPCSiteVPN. A gateway can be shared, and another object's connections stay.
func (r *Reconciler) ownsConnection(vpn *v1alpha1.VPCSiteVPN, name string) bool {
	return strings.HasPrefix(name, r.ownedPrefix("vpnc", vpn))
}
