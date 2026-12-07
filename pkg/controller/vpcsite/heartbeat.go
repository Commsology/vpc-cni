package vpcsite

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/heartbeat"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// Heartbeat lets this site see the other site's state through two buckets, one
// each. It can only demote this site: a site that is Active at a lower epoch
// than a live peer acts as Standby, and stays so until a positive signal (see
// SiteHeartbeatStatus.Demoted). A bucket error, a missing, stale or unsigned
// beat never promotes the site and never ends a demotion.
type Heartbeat struct {
	// Store is this site's own bucket: the only one it can write.
	Store heartbeat.Store
	// PeerStore is the other site's bucket: this site only reads it, so the
	// IAM key of one site cannot write the other site's beat.
	PeerStore heartbeat.Store
	// Key signs this site's beat; PeerKey checks the other site's.
	Key     ed25519.PrivateKey
	PeerKey ed25519.PublicKey
	// PeerSite is the other site's name.
	PeerSite string
	// Interval is how often this site writes its beat and looks at the peer's.
	Interval time.Duration
	// TTL is how old a beat may be and still count.
	TTL time.Duration

	mu          sync.Mutex
	lastAttempt time.Time
}

// due reports whether it is time to write, and records the attempt.
func (h *Heartbeat) due(now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if !h.lastAttempt.IsZero() && now.Sub(h.lastAttempt) < h.Interval {
		return false
	}
	h.lastAttempt = now
	return true
}

func beatKey(site string) string { return "heartbeat/" + site + ".json" }

// heartbeat publishes this site's beat, reads the other site's, and decides
// whether this site steps down. When it does, the rest of the pass sees the
// site as Standby; the VPCSite itself is not changed.
func (r *Reconciler) heartbeat(ctx context.Context, p *pass) {
	hb := r.Heartbeat
	if hb == nil {
		p.site.Status.Heartbeat = nil
		return
	}
	var msgs []string
	spec := p.site.Spec
	if hb.due(p.now) {
		data, err := heartbeat.Sign(hb.Key, heartbeat.Beat{Site: spec.Name, Epoch: spec.Epoch, State: spec.State, Time: p.now})
		if err == nil {
			err = hb.Store.Put(ctx, beatKey(spec.Name), data)
		}
		if err != nil {
			msgs = append(msgs, "write this site's heartbeat: "+err.Error())
		}
	}

	st := &v1alpha1.SiteHeartbeatStatus{}
	var peer *heartbeat.Beat
	data, err := hb.PeerStore.Get(ctx, beatKey(hb.PeerSite))
	switch {
	case errors.Is(err, heartbeat.ErrNotFound):
		msgs = append(msgs, "the other site has published no heartbeat")
	case err != nil:
		msgs = append(msgs, "read the other site's heartbeat: "+err.Error())
	default:
		b, verr := heartbeat.Verify(hb.PeerKey, data, hb.PeerSite, p.now, hb.TTL)
		if verr != nil {
			msgs = append(msgs, "ignored the other site's heartbeat: "+verr.Error())
			break
		}
		peer = &b
		seen := metav1.NewTime(b.Time)
		st.PeerState, st.PeerEpoch, st.PeerSeenAt = b.State, b.Epoch, &seen
	}

	// A demotion is latched. It ends on a positive signal only: a verified,
	// fresh beat showing the peer Standby or at an epoch no higher than ours.
	// Or when a person changes the site's state or epoch.
	latched := p.old.Heartbeat != nil && p.old.Heartbeat.Demoted &&
		spec.State == "Active" && spec.Epoch == p.old.Heartbeat.DemotedEpoch
	d := heartbeat.Decide(spec.State, spec.Epoch, peer)
	switch {
	case d.Demote:
		r.demote(p, st, d.Reason)
	case latched && peer != nil:
		// The peer's beat is good and fresh, and it does not outrank us.
		msgs = append(msgs, "the other site is "+peer.State+" at epoch "+strconv.FormatInt(peer.Epoch, 10)+"; this site may go live again")
	case latched:
		r.demote(p, st, "no fresh, signed heartbeat from the other site shows it is Standby or at a lower epoch; this site stays Standby until one does, or until its VPCSite state or epoch is changed on purpose")
	}
	st.Message = strings.Join(msgs, "; ")
	p.site.Status.Heartbeat = st
}

// demote makes the rest of the pass see the site as Standby. The VPCSite itself
// is not changed.
func (r *Reconciler) demote(p *pass, st *v1alpha1.SiteHeartbeatStatus, reason string) {
	st.Demoted, st.DemotedEpoch = true, p.site.Spec.Epoch
	p.demoted, p.demoteReason = true, reason
	p.site.Spec.State = "Standby"
	// The peer holds the range now. Going live again later is a full swap:
	// deny the peer, wait for a clean route report, then open.
	link := &p.site.Status.Link
	link.PeerDeniedEpoch, link.PeerDeniedAt, link.Report = 0, nil, nil
	if p.old.Heartbeat == nil || !p.old.Heartbeat.Demoted {
		r.event(p, "Warning", "SiteDemoted", reason)
	}
}

// heartbeatRequeue keeps the next look within the heartbeat interval.
func (r *Reconciler) heartbeatRequeue(res ctrl.Result) ctrl.Result {
	if r.Heartbeat != nil && r.Heartbeat.Interval > 0 && (res.RequeueAfter == 0 || res.RequeueAfter > r.Heartbeat.Interval) {
		res.RequeueAfter = r.Heartbeat.Interval
	}
	return res
}

// HeartbeatFromEnv builds the heartbeat from the operator's environment. It
// returns nil when SITE_HEARTBEAT_PEER is empty. Anything else that is missing
// or wrong is an error, so a half-set heartbeat never looks like a working one.
// The TTL must be longer than the interval, or a healthy peer would look stale.
func HeartbeatFromEnv(getenv func(string) string) (*Heartbeat, error) {
	peer := getenv("SITE_HEARTBEAT_PEER")
	if peer == "" {
		return nil, nil
	}
	seconds := func(name string, def time.Duration) (time.Duration, error) {
		v := getenv(name)
		if v == "" {
			return def, nil
		}
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			return 0, fmt.Errorf("%s must be a whole number of seconds above 0, got %q", name, v)
		}
		return time.Duration(n) * time.Second, nil
	}
	interval, err := seconds("SITE_HEARTBEAT_INTERVAL_SECONDS", 30*time.Second)
	if err != nil {
		return nil, err
	}
	ttl, err := seconds("SITE_HEARTBEAT_TTL_SECONDS", 2*time.Minute)
	if err != nil {
		return nil, err
	}
	if ttl <= interval {
		return nil, fmt.Errorf("SITE_HEARTBEAT_TTL_SECONDS (%s) must be longer than SITE_HEARTBEAT_INTERVAL_SECONDS (%s)", ttl, interval)
	}
	priv, err := heartbeat.ParsePrivateKey(getenv("SITE_HEARTBEAT_SIGNING_KEY"))
	if err != nil {
		return nil, err
	}
	pub, err := heartbeat.ParsePublicKey(getenv("SITE_HEARTBEAT_PEER_PUBLIC_KEY"))
	if err != nil {
		return nil, err
	}
	apiKey := getenv("SITE_HEARTBEAT_COS_API_KEY")
	if apiKey == "" {
		return nil, errors.New("SITE_HEARTBEAT_COS_API_KEY is not set")
	}
	own, peerBucket := getenv("SITE_HEARTBEAT_BUCKET"), getenv("SITE_HEARTBEAT_PEER_BUCKET")
	if own == peerBucket {
		return nil, errors.New("SITE_HEARTBEAT_BUCKET and SITE_HEARTBEAT_PEER_BUCKET must be two different buckets, so one site's key cannot write the other site's beat")
	}
	open := func(bucket string) (heartbeat.Store, error) {
		return heartbeat.NewCOS(heartbeat.COSConfig{
			Endpoint: getenv("SITE_HEARTBEAT_ENDPOINT"), Bucket: bucket, TokenSource: vpc.NewIAMTokenSource(apiKey),
		})
	}
	store, err := open(own)
	if err != nil {
		return nil, err
	}
	peerStore, err := open(peerBucket)
	if err != nil {
		return nil, err
	}
	return &Heartbeat{Store: store, PeerStore: peerStore, Key: priv, PeerKey: pub, PeerSite: peer, Interval: interval, TTL: ttl}, nil
}
