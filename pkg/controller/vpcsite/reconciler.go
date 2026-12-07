package vpcsite

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/cis"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/metrics"
	sitepkg "github.com/IBM/rovs-vpc-cni-lite/pkg/site"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/transitgateway"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const (
	resync      = 5 * time.Minute
	stepRequeue = 5 * time.Second
	waitRequeue = 20 * time.Second
)

// Reconciler moves the shared ranges between the two sites of a pair. It runs
// one step a pass, so each change is saved in status before the next.
type Reconciler struct {
	client.Client
	// APIReader reads the site past the cache, so a stale copy cannot act twice.
	APIReader client.Reader
	Scheme    *runtime.Scheme
	TGW       transitgateway.Client
	Tags      vpc.TagService
	ClusterID string
	// SiteName is this cluster's site (SITE_NAME).
	SiteName string
	// Region is this cluster's VPC region (VPC_REGION), for the zonal DR warning.
	Region string
	// CIS updates the public DNS records of an Active site.
	CIS cis.Client
	// VPN reads the VPN connections a link names as its backup. It may be nil.
	VPN vpc.VPNService
	// Heartbeat shows this site the other site's state. nil leaves it off.
	Heartbeat *Heartbeat
	// gaugeSites maps an object name to the site name its gauges use.
	gaugeSites sync.Map
	// bothActive maps an object name to the epoch BothSitesActive was sent for.
	bothActive sync.Map
	Now        func() time.Time
	Recorder   record.EventRecorder
}

// pass carries one reconcile's reads.
type pass struct {
	site      *v1alpha1.VPCSite
	link      *v1alpha1.SiteLink
	ownF      []transitgateway.PrefixFilter
	peerF     []transitgateway.PrefixFilter
	force     bool
	now       time.Time
	wasHealth bool
	// readOwn and readPeer are true once that connection's filters were read.
	readOwn, readPeer bool
	// err is the API error behind a block, if any.
	err error
	// gwMessages is each gateway's status message, by namespace/name.
	gwMessages map[string]string
	// gwRead is true once this pass read the gateways.
	gwRead bool
	// peerNetwork is the other site's network CRN, when its connection was read.
	peerNetwork string
	peerRead    bool
	// old is the status as the pass found it, for events on a change.
	old v1alpha1.VPCSiteStatus
	// demoted is true when the other site's heartbeat makes this site act as
	// Standby for the pass; demoteReason says why.
	demoted      bool
	demoteReason string
	// converged is true once the link and the state are applied this pass,
	// so the gateway list is current even while DNS waits or blocks.
	converged bool
	// after holds what to record once the status is saved: events and
	// metrics that a failed save must not repeat.
	after []func()
}

func (r *Reconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	res, err := r.reconcile(ctx, req)
	return r.heartbeatRequeue(res), err
}

func (r *Reconciler) reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	site := &v1alpha1.VPCSite{}
	reader := r.APIReader
	if reader == nil {
		reader = r.Client
	}
	if err := reader.Get(ctx, req.NamespacedName, site); err != nil {
		if apierrors.IsNotFound(err) {
			// Deleting a site leaves every filter in place: removing a Standby
			// deny would let both sites announce the range.
			r.dropGauges(req.Name)
			r.bothActive.Delete(req.Name)
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	p := &pass{site: site, link: site.Spec.Link, now: r.Now(), wasHealth: site.Status.Link.Healthy, old: *site.Status.DeepCopy()}

	switch {
	case r.SiteName == "":
		return r.block(ctx, p, "site.name is not set on this cluster")
	case site.Spec.Name != r.SiteName:
		return r.block(ctx, p, fmt.Sprintf("this cluster is site %q; the VPCSite names %q", r.SiteName, site.Spec.Name))
	case site.Spec.Epoch < site.Status.Epoch:
		return r.block(ctx, p, fmt.Sprintf("the epoch went down from %d to %d", site.Status.Epoch, site.Spec.Epoch))
	}
	var all v1alpha1.VPCSiteList
	if err := reader.List(ctx, &all); err != nil {
		return r.block(ctx, p, fmt.Sprintf("list the VPCSites: %v", err))
	}
	if names := sitepkg.Named(all.Items, site.Spec.Name); len(names) > 1 {
		// Two objects for one site would act on the link in turn.
		return r.block(ctx, p, sitepkg.DuplicateError(site.Spec.Name, names).Error())
	}
	r.heartbeat(ctx, p)
	if err := r.readGateways(ctx, p); err != nil {
		return r.block(ctx, p, fmt.Sprintf("read the gateways: %v", err))
	}
	if msg := gatewayBlock(site, site.Status.Gateways, p.gwMessages); msg != "" {
		return r.block(ctx, p, msg)
	}
	if p.link == nil {
		return r.converged(ctx, p)
	}
	if msg := r.read(ctx, p); msg != "" {
		return r.block(ctx, p, msg)
	}
	return r.step(ctx, p)
}

// read checks the gateway and both connections and reads their filters. It
// returns what blocks the site, or "".
func (r *Reconciler) read(ctx context.Context, p *pass) string {
	gw, err := r.TGW.GetGateway(ctx, p.link.TransitGatewayID)
	if err != nil {
		return r.failed(p, err, "read Transit Gateway %s: %v", p.link.TransitGatewayID)
	}
	tags, err := r.Tags.ListAttachedTags(ctx, gw.CRN)
	if err != nil {
		return r.failed(p, err, "read the tags of Transit Gateway %s: %v", p.link.TransitGatewayID)
	}
	if !vpc.HasClusterTag(tags, r.ClusterID) {
		return fmt.Sprintf("Transit Gateway %s does not carry the tag %s", p.link.TransitGatewayID, vpc.ClusterTag(r.ClusterID))
	}
	own, err := r.TGW.GetConnection(ctx, p.link.TransitGatewayID, p.link.ConnectionID)
	if err != nil {
		return r.failed(p, err, "read this site's connection %s: %v", p.link.ConnectionID)
	}
	if own.Status != "attached" {
		return fmt.Sprintf("this site's connection %s is %s, not attached", p.link.ConnectionID, own.Status)
	}
	peer, err := r.TGW.GetConnection(ctx, p.link.TransitGatewayID, p.link.PeerConnectionID)
	p.site.Status.Link.Healthy = err == nil && peer.Status == "attached"
	r.readBackup(ctx, p)
	if err == nil {
		p.peerNetwork, p.peerRead = peer.NetworkID, true
	}
	if p.ownF, err = r.TGW.ListPrefixFilters(ctx, p.link.TransitGatewayID, p.link.ConnectionID); err != nil {
		return r.failed(p, err, "read the filters on this site's connection %s: %v", p.link.ConnectionID)
	}
	p.readOwn = true
	p.force = p.site.Annotations[v1alpha1.ForceActivateAnnotation] == strconv.FormatInt(p.site.Spec.Epoch, 10)
	p.peerF, err = r.TGW.ListPrefixFilters(ctx, p.link.TransitGatewayID, p.link.PeerConnectionID)
	p.readPeer = err == nil
	if err != nil && p.site.Spec.State == "Active" && !p.force {
		return r.failed(p, err, "read the filters on the other site's connection %s: %v", p.link.PeerConnectionID)
	}
	return ""
}

func (r *Reconciler) view(ctx context.Context, p *pass) LinkView {
	st := &p.site.Status.Link
	v := LinkView{
		State: p.site.Spec.State, Prefixes: p.link.SharedPrefixes, Own: p.ownF, Peer: p.peerF,
		PeerDeniedThisEpoch: st.PeerDeniedEpoch == p.site.Spec.Epoch, PeerConnID: p.link.PeerConnectionID,
		Force: p.force, Now: p.now,
	}
	if st.PeerDeniedAt != nil {
		t := st.PeerDeniedAt.Time
		v.PeerDeniedAt = &t
	}
	if st.Report != nil {
		if rep, err := r.TGW.GetRouteReport(ctx, p.link.TransitGatewayID, st.Report.ID); err == nil {
			t := st.Report.RequestedAt.Time
			v.Report, v.RequestedAt = rep, &t
		}
	}
	return v
}

// step runs the first step of the plan; with force, a failed peer step is
// skipped and the next one runs.
func (r *Reconciler) step(ctx context.Context, p *pass) (ctrl.Result, error) {
	v := r.view(ctx, p)
	steps := PlanLink(v)
	st := &p.site.Status.Link
	if v.State == "Active" && !v.PeerDeniedThisEpoch && !hasPeerAdd(steps) {
		// The peer is already denied (by its own Standby, or by this site
		// before): note it for this epoch, time the report gate from now, and
		// plan again, so an older report cannot open this site.
		r.markPeerDenied(p)
		v = r.view(ctx, p)
		steps = PlanLink(v)
	}
	for i, s := range steps {
		switch s.Kind {
		case Wait:
			return r.progress(ctx, p, s.Reason, waitRequeue)
		case RequestReport:
			rep, err := r.TGW.CreateRouteReport(ctx, p.link.TransitGatewayID)
			if err != nil {
				p.err = err
				return r.block(ctx, p, fmt.Sprintf("request a route report: %v", err))
			}
			st.Report = &v1alpha1.PendingReport{ID: rep.ID, RequestedAt: metav1.NewTime(p.now)}
			return r.progress(ctx, p, "waiting for the Transit Gateway route report", stepRequeue)
		case AddDeny:
			conn := r.conn(p, s.Side)
			le := int64(32)
			_, err := r.TGW.CreatePrefixFilter(ctx, p.link.TransitGatewayID, conn,
				transitgateway.PrefixFilter{Action: "deny", Prefix: s.Prefix, LE: &le}, s.FilterID)
			if err != nil {
				if s.Side == Peer && p.force {
					if !hasPeerAdd(steps[i+1:]) {
						r.markPeerDenied(p)
					}
					continue
				}
				p.err = err
				return r.block(ctx, p, fmt.Sprintf("deny %s on connection %s: %v%s", s.Prefix, conn, err, limitAdvice(err)))
			}
			if s.Side == Peer {
				if p.site.Status.Link.PeerDeniedAt == nil || !hasPeerAdd(steps[i+1:]) {
					now := metav1.NewTime(p.now)
					st.PeerDeniedAt = &now
				}
				if !hasPeerAdd(steps[i+1:]) {
					st.PeerDeniedEpoch = p.site.Spec.Epoch
				}
			}
			return r.progress(ctx, p, fmt.Sprintf("denied %s on connection %s", s.Prefix, conn), stepRequeue)
		case RemoveDeny:
			conn := r.conn(p, s.Side)
			if err := r.TGW.DeletePrefixFilter(ctx, p.link.TransitGatewayID, conn, s.FilterID); err != nil && !transitgateway.IsNotFound(err) {
				p.err = err
				return r.block(ctx, p, fmt.Sprintf("remove the deny for %s on connection %s: %v", s.Prefix, conn, err))
			}
			return r.progress(ctx, p, fmt.Sprintf("opened %s on connection %s", s.Prefix, conn), stepRequeue)
		}
	}
	return r.converged(ctx, p)
}

func hasPeerAdd(steps []Step) bool {
	for _, s := range steps {
		if s.Kind == AddDeny && s.Side == Peer {
			return true
		}
	}
	return false
}

func (r *Reconciler) markPeerDenied(p *pass) {
	st := &p.site.Status.Link
	st.PeerDeniedEpoch = p.site.Spec.Epoch
	now := metav1.NewTime(p.now)
	st.PeerDeniedAt = &now
	st.Report = nil
}

func (r *Reconciler) conn(p *pass, side Side) string {
	if side == Peer {
		return p.link.PeerConnectionID
	}
	return p.link.ConnectionID
}

// deniedLists records which shared prefixes each connection denies, as last read.
func deniedLists(p *pass) (own, peer []string) {
	if p.link == nil {
		return nil, nil
	}
	for _, x := range p.link.SharedPrefixes {
		if denyFor(p.ownF, x) != nil {
			own = append(own, x)
		}
		if denyFor(p.peerF, x) != nil {
			peer = append(peer, x)
		}
	}
	return own, peer
}

func (r *Reconciler) progress(ctx context.Context, p *pass, msg string, after time.Duration) (ctrl.Result, error) {
	p.site.Status.Phase = "Activating"
	if p.site.Spec.State == "Standby" {
		p.site.Status.Phase = "Ready"
	}
	r.bothActiveEvent(p, msg)
	p.site.Status.Readiness = []string{msg}
	r.setReady(p, metav1.ConditionFalse, "InProgress", msg)
	return ctrl.Result{RequeueAfter: after}, r.save(ctx, p)
}

func (r *Reconciler) block(ctx context.Context, p *pass, msg string) (ctrl.Result, error) {
	log.FromContext(ctx).Info("VPCSite blocked", "site", p.site.Name, "reason", msg)
	p.site.Status.Phase = "Blocked"
	p.site.Status.Readiness = []string{msg}
	r.setReady(p, metav1.ConditionFalse, "Blocked", msg)
	after := resync
	if p.err != nil && transitgateway.IsTransient(p.err) {
		// A passing API error must not hold an activation for minutes.
		after = waitRequeue
	}
	return ctrl.Result{RequeueAfter: after}, r.save(ctx, p)
}

// limitAdvice says what to do when the gateway refuses a filter over a limit.
func limitAdvice(err error) string {
	var apiErr *transitgateway.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode < 500 && strings.Contains(strings.ToLower(apiErr.Message), "limit") {
		return "; remove a prefix filter or ask IBM to raise the limit"
	}
	return ""
}

// failed records the API error behind a blocking message and returns the message.
func (r *Reconciler) failed(p *pass, err error, format string, args ...any) string {
	p.err = err
	return fmt.Sprintf(format, append(args, err)...)
}

func (r *Reconciler) converged(ctx context.Context, p *pass) (ctrl.Result, error) {
	s := &p.site.Status
	p.converged = true
	if p.site.Spec.State == "Active" && s.Epoch < p.site.Spec.Epoch && p.link != nil {
		var secs int64
		if s.Link.PeerDeniedAt != nil {
			secs = int64(p.now.Sub(s.Link.PeerDeniedAt.Time).Seconds())
		}
		s.LastActivation = &v1alpha1.SiteActivation{Epoch: p.site.Spec.Epoch, Time: metav1.NewTime(p.now), Seconds: secs}
		p.after = append(p.after, func() { metrics.SiteActivationSeconds.Observe(float64(secs)) })
		r.event(p, "Normal", "SiteActivated", fmt.Sprintf("site %s is Active for epoch %d (%d s)", p.site.Spec.Name, p.site.Spec.Epoch, secs))
	}
	if p.site.Spec.State == "Standby" && p.old.State == "Active" {
		r.event(p, "Normal", "SiteDeactivated", fmt.Sprintf("site %s is Standby for epoch %d", p.site.Spec.Name, p.site.Spec.Epoch))
	}
	s.Phase, s.State, s.Epoch, s.Readiness = "Ready", p.site.Spec.State, p.site.Spec.Epoch, nil
	if p.demoted {
		// The epoch was not applied: this site stepped down instead.
		s.Epoch = p.old.Epoch
	}
	s.Link.Report = nil
	switch {
	case p.site.Spec.DNS == nil:
		s.PublicAddresses = nil
	case p.site.Spec.State != "Active":
		r.standbyAddresses(ctx, p)
	default:
		if done, msg, blocked := r.dns(ctx, p); !done {
			if blocked {
				p.err = nil
				return r.block(ctx, p, msg)
			}
			return r.progress(ctx, p, msg, waitRequeue)
		}
	}
	r.setReady(p, metav1.ConditionTrue, "Converged", fmt.Sprintf("site %s is %s", p.site.Spec.Name, p.site.Spec.State))
	return ctrl.Result{RequeueAfter: resync}, r.save(ctx, p)
}

func (r *Reconciler) setReady(p *pass, status metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(&p.site.Status.Conditions, metav1.Condition{
		Type: "Ready", Status: status, Reason: reason, Message: msg, ObservedGeneration: p.site.Generation,
	})
}

func (r *Reconciler) save(ctx context.Context, p *pass) error {
	own, peer := deniedLists(p)
	if p.readOwn {
		p.site.Status.Link.DeniedOwn = own
	}
	if p.readPeer {
		p.site.Status.Link.DeniedPeer = peer
	}
	st := &p.site.Status
	// Once this pass applied the state, the gateway list is current: the
	// networks are live even while DNS waits or blocks.
	st.NetworksReady = p.gwRead && (networksReady(st) || p.converged && gatewaysLive(st))
	r.signal(p)
	if p.wasHealth && !st.Link.Healthy {
		r.event(p, "Warning", "LinkUnhealthy", "a connection of the site link is not attached")
	}
	if err := r.Status().Update(ctx, p.site); err != nil {
		return err
	}
	r.flush(p)
	return nil
}

// event records an event once the status that explains it is saved.
func (r *Reconciler) event(p *pass, kind, reason, msg string) {
	p.after = append(p.after, func() { r.eventNow(p, kind, reason, msg) })
}

// eventNow records an event at once, for a change made outside the status.
func (r *Reconciler) eventNow(p *pass, kind, reason, msg string) {
	if r.Recorder != nil {
		r.Recorder.Event(p.site, kind, reason, msg)
	}
}

// flush records what the pass held back until its status was saved.
func (r *Reconciler) flush(p *pass) {
	for _, f := range p.after {
		f()
	}
	p.after = nil
}

// SetupWithManager registers the reconciler.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager) error {
	r.Recorder = mgr.GetEventRecorderFor("vpcsite-controller")
	if r.APIReader == nil {
		r.APIReader = mgr.GetAPIReader()
	}
	if r.Now == nil {
		r.Now = time.Now
	}
	return ctrl.NewControllerManagedBy(mgr).For(&v1alpha1.VPCSite{}).
		Watches(&v1alpha1.VPCNetworkGateway{}, handler.EnqueueRequestsFromMapFunc(r.gatewaysToSites), builder.WithPredicates(gatewayReadinessPredicate)).
		Complete(r)
}
