package vpcsite

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/heartbeat"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/transitgateway"
)

// memStore is the bucket both sites share.
type memStore struct {
	objs   map[string][]byte
	getErr error
	putErr error
	puts   int
}

func (m *memStore) Put(_ context.Context, key string, data []byte) error {
	if m.putErr != nil {
		return m.putErr
	}
	m.puts++
	m.objs[key] = data
	return nil
}

func (m *memStore) Get(_ context.Context, key string) ([]byte, error) {
	if m.getErr != nil {
		return nil, m.getErr
	}
	d, ok := m.objs[key]
	if !ok {
		return nil, heartbeat.ErrNotFound
	}
	return d, nil
}

type hbWorld struct {
	*harness
	store *memStore // this site's bucket: the only one it writes
	// peerStore is the other site's bucket: this site only reads it.
	peerStore *memStore
	ownPub    ed25519.PublicKey
	peerPub   ed25519.PublicKey
	peerKey   ed25519.PrivateKey
}

// hbHarness is a DR site with the heartbeat on and prod as its peer.
func hbHarness(t *testing.T, site *v1alpha1.VPCSite, w *world) *hbWorld {
	t.Helper()
	h := newHarness(t, site, w)
	ownPub, ownKey, _ := ed25519.GenerateKey(rand.Reader)
	peerPub, peerKey, _ := ed25519.GenerateKey(rand.Reader)
	st, peerSt := &memStore{objs: map[string][]byte{}}, &memStore{objs: map[string][]byte{}}
	h.r.Heartbeat = &Heartbeat{Store: st, PeerStore: peerSt, Key: ownKey, PeerKey: peerPub, PeerSite: "prod", Interval: 30 * time.Second, TTL: 2 * time.Minute}
	return &hbWorld{harness: h, store: st, peerStore: peerSt, ownPub: ownPub, peerPub: peerPub, peerKey: peerKey}
}

func (x *hbWorld) peerBeat(t *testing.T, state string, epoch int64, age time.Duration) {
	t.Helper()
	data, err := heartbeat.Sign(x.peerKey, heartbeat.Beat{Site: "prod", Epoch: epoch, State: state, Time: x.w.now.Add(-age)})
	if err != nil {
		t.Fatal(err)
	}
	x.peerStore.objs["heartbeat/prod.json"] = data
}

// settle runs passes, moving the clock, until the site is Ready.
func (x *hbWorld) settle(t *testing.T) *v1alpha1.VPCSite {
	t.Helper()
	var got *v1alpha1.VPCSite
	for i := 0; i < 30; i++ {
		_, got = x.pass(t)
		if got.Status.Phase == "Ready" && len(got.Status.Readiness) == 0 {
			return got
		}
		x.w.now = x.w.now.Add(20 * time.Second)
	}
	t.Fatalf("not Ready after 30 passes: %v", got.Status.Readiness)
	return nil
}

// A site that was live: Active, own range open, the peer denied.
func liveSite(epoch int64) (*v1alpha1.VPCSite, *world) {
	w := newWorld()
	w.filters["c-peer"] = []transitgateway.PrefixFilter{deny("p1", t0.Add(-time.Hour))}
	site := siteObj("dr", "Active", epoch)
	site.Status = v1alpha1.VPCSiteStatus{Phase: "Ready", State: "Active", Epoch: epoch}
	site.Status.Link.PeerDeniedEpoch = epoch
	pd := metav1Time(t0.Add(-time.Hour))
	site.Status.Link.PeerDeniedAt = &pd
	return site, w
}

func TestHeartbeat_PublishesThisSitesSignedBeat(t *testing.T) {
	x := hbHarness(t, siteObj("dr", "Standby", 4), newWorld())
	x.pass(t)
	data, ok := x.store.objs["heartbeat/dr.json"]
	if !ok {
		t.Fatal("no beat published at heartbeat/dr.json")
	}
	b, err := heartbeat.Verify(x.ownPub, data, "dr", x.w.now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if b.State != "Standby" || b.Epoch != 4 {
		t.Fatalf("beat %+v, want Standby at epoch 4", b)
	}
}

func TestHeartbeat_PublishIsThrottled(t *testing.T) {
	x := hbHarness(t, siteObj("dr", "Standby", 1), newWorld())
	x.pass(t)
	x.pass(t)
	x.pass(t)
	if x.store.puts != 1 {
		t.Fatalf("puts = %d, want 1 within one interval", x.store.puts)
	}
	x.w.now = x.w.now.Add(31 * time.Second)
	x.pass(t)
	if x.store.puts != 2 {
		t.Fatalf("puts = %d, want 2 after the interval", x.store.puts)
	}
}

// The site that was Active at a lower epoch steps down and shuts its range.
func TestHeartbeat_LowerEpochActiveSiteStepsDown(t *testing.T) {
	site, w := liveSite(2)
	x := hbHarness(t, site, w)
	x.peerBeat(t, "Active", 3, 10*time.Second)
	got := x.settle(t)
	if got.Status.State != "Standby" {
		t.Errorf("state %q, want Standby", got.Status.State)
	}
	if !w.denied("c-own") {
		t.Error("this site still announces the range")
	}
	if got.Status.Epoch != 2 {
		t.Errorf("status epoch %d, want the old applied epoch 2 kept", got.Status.Epoch)
	}
	hb := got.Status.Heartbeat
	if hb == nil || !hb.Demoted || hb.PeerEpoch != 3 || hb.PeerState != "Active" {
		t.Fatalf("heartbeat status %+v, want demoted by the peer at epoch 3", hb)
	}
	if !hasWarning(got, "acts as Standby") {
		t.Errorf("warnings %v, want the demotion", got.Status.Warnings)
	}
	if n := countPrefix(events(x.harness), "Warning SiteDemoted"); n != 1 {
		t.Errorf("SiteDemoted events = %d, want 1", n)
	}
}

func TestHeartbeat_DemotionEventIsSentOnce(t *testing.T) {
	site, w := liveSite(2)
	x := hbHarness(t, site, w)
	x.peerBeat(t, "Active", 3, 0)
	x.settle(t)
	for i := 0; i < 3; i++ {
		x.w.now = x.w.now.Add(31 * time.Second)
		x.peerBeat(t, "Active", 3, 0)
		x.pass(t)
	}
	if n := countPrefix(events(x.harness), "Warning SiteDemoted"); n > 1 {
		t.Errorf("SiteDemoted events = %d, want 1", n)
	}
}

// Nothing in the peer's beat may make this site go live.
func TestHeartbeat_OtherBeatsLeaveTheSiteAlone(t *testing.T) {
	cases := []struct {
		name  string
		state string
		epoch int64
	}{
		{"same epoch", "Active", 2},
		{"lower epoch", "Active", 1},
		{"peer Standby at a higher epoch", "Standby", 9},
	}
	for _, c := range cases {
		site, w := liveSite(2)
		x := hbHarness(t, site, w)
		x.peerBeat(t, c.state, c.epoch, 0)
		got := x.settle(t)
		if got.Status.State != "Active" || w.denied("c-own") {
			t.Errorf("%s: state %q, own denied %v; want Active and open", c.name, got.Status.State, w.denied("c-own"))
		}
		if hb := got.Status.Heartbeat; hb != nil && hb.Demoted {
			t.Errorf("%s: demoted", c.name)
		}
	}
}

// A beat nobody can vouch for is ignored, and the reason is shown.
func TestHeartbeat_UntrustedBeatsAreIgnored(t *testing.T) {
	_, otherKey, _ := ed25519.GenerateKey(rand.Reader)
	cases := map[string]func(x *hbWorld){
		"signed with another key": func(x *hbWorld) {
			d, _ := heartbeat.Sign(otherKey, heartbeat.Beat{Site: "prod", Epoch: 9, State: "Active", Time: x.w.now})
			x.peerStore.objs["heartbeat/prod.json"] = d
		},
		"stale": func(x *hbWorld) { x.peerBeat(t, "Active", 9, 10*time.Minute) },
		"garbage": func(x *hbWorld) {
			x.peerStore.objs["heartbeat/prod.json"] = []byte("not a heartbeat")
		},
	}
	for name, set := range cases {
		site, w := liveSite(2)
		x := hbHarness(t, site, w)
		set(x)
		got := x.settle(t)
		if got.Status.State != "Active" || w.denied("c-own") {
			t.Errorf("%s: the site was demoted by a beat it cannot trust", name)
		}
		if hb := got.Status.Heartbeat; hb == nil || hb.Demoted || hb.Message == "" {
			t.Errorf("%s: heartbeat status %+v, want a message and no demotion", name, hb)
		}
	}
}

func TestHeartbeat_NoBeatYetIsSaid(t *testing.T) {
	site, w := liveSite(2)
	x := hbHarness(t, site, w)
	got := x.settle(t)
	hb := got.Status.Heartbeat
	if hb == nil || hb.Demoted || !strings.Contains(hb.Message, "no heartbeat") {
		t.Fatalf("heartbeat status %+v, want the missing beat said", hb)
	}
}

// Bucket trouble never blocks the site, never demotes it, and is shown.
func TestHeartbeat_BucketErrorsNeverBlock(t *testing.T) {
	site, w := liveSite(2)
	x := hbHarness(t, site, w)
	x.peerStore.getErr = errors.New("object storage answered 503")
	x.store.putErr = errors.New("object storage answered 403")
	got := x.settle(t)
	if got.Status.State != "Active" || w.denied("c-own") {
		t.Fatal("a bucket error changed the site")
	}
	hb := got.Status.Heartbeat
	if hb == nil || !strings.Contains(hb.Message, "503") || !strings.Contains(hb.Message, "403") {
		t.Fatalf("heartbeat status %+v, want both errors named", hb)
	}
}

// demotedWorld is a live DR site at epoch 2 that a live prod at epoch 3 has
// just demoted. Prod has opened its own connection and denied ours.
func demotedWorld(t *testing.T) (*hbWorld, *world) {
	t.Helper()
	site, w := liveSite(2)
	w.filters["c-peer"] = nil
	w.filters["c-own"] = []transitgateway.PrefixFilter{deny("by-peer", t0.Add(-time.Minute))}
	site.Status.Link.PeerDeniedEpoch = 0
	x := hbHarness(t, site, w)
	x.peerBeat(t, "Active", 3, 0)
	if got := x.settle(t); got.Status.State != "Standby" || !got.Status.Heartbeat.Demoted {
		t.Fatalf("not demoted: state %q heartbeat %+v", got.Status.State, got.Status.Heartbeat)
	}
	return x, w
}

// A demotion holds until a beat says it is safe. No beat, an unreadable beat,
// a forged beat and an old beat all leave the site Standby: both sites must
// never be Active.
func TestHeartbeat_DemotionHoldsWithoutAPositiveSignal(t *testing.T) {
	forgeKey := func() ed25519.PrivateKey { _, k, _ := ed25519.GenerateKey(rand.Reader); return k }()
	cases := map[string]func(x *hbWorld){
		"the beat is gone": func(x *hbWorld) { delete(x.peerStore.objs, "heartbeat/prod.json") },
		"the bucket cannot be read": func(x *hbWorld) {
			x.peerStore.getErr = errors.New("object storage answered 503")
		},
		"the beat is garbage": func(x *hbWorld) { x.peerStore.objs["heartbeat/prod.json"] = []byte("x") },
		"the beat is forged and says Standby": func(x *hbWorld) {
			d, _ := heartbeat.Sign(forgeKey, heartbeat.Beat{Site: "prod", Epoch: 0, State: "Standby", Time: x.w.now})
			x.peerStore.objs["heartbeat/prod.json"] = d
		},
		"the beat is old": func(x *hbWorld) { /* the clock moves on below */ },
	}
	for name, set := range cases {
		x, w := demotedWorld(t)
		set(x)
		x.w.now = x.w.now.Add(10 * time.Minute)
		got := x.settle(t)
		if got.Status.State != "Standby" || !got.Status.Heartbeat.Demoted {
			t.Errorf("%s: state %q demoted %v; want it to stay Standby and demoted", name, got.Status.State, got.Status.Heartbeat.Demoted)
		}
		if !w.denied("c-own") {
			t.Errorf("%s: this site announces the range again", name)
		}
		if !hasWarning(got, "Demoted") {
			t.Errorf("%s: warnings %v, want the demotion kept in view", name, got.Status.Warnings)
		}
	}
}

// Only a good fresh beat that shows the peer is Standby, or Active at an epoch
// no higher than ours, lets the site go live again, by the normal swap.
func TestHeartbeat_APositiveSignalEndsTheDemotion(t *testing.T) {
	for _, c := range []struct {
		name  string
		state string
		epoch int64
	}{
		{"the peer is Standby", "Standby", 3},
		{"the peer is Active at our epoch", "Active", 2},
		{"the peer is Active below our epoch", "Active", 1},
	} {
		x, w := demotedWorld(t)
		x.w.now = x.w.now.Add(time.Minute)
		x.peerBeat(t, c.state, c.epoch, 0)
		got := x.settle(t)
		if got.Status.Heartbeat.Demoted {
			t.Errorf("%s: still demoted", c.name)
		}
		if got.Status.State != "Active" || w.denied("c-own") {
			t.Errorf("%s: state %q, own denied %v; want Active and open", c.name, got.Status.State, w.denied("c-own"))
		}
	}
}

// An operator who changes the site's state or epoch ends the latch: that is a
// decision by a person.
func TestHeartbeat_AnOperatorChangeEndsTheLatch(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(s *v1alpha1.VPCSite)
		demote bool
	}{
		{"epoch raised above the peer's", func(s *v1alpha1.VPCSite) { s.Spec.Epoch = 5 }, false},
		{"epoch raised but still below the peer's", func(s *v1alpha1.VPCSite) { s.Spec.Epoch = 3 }, false},
		{"state set to Standby", func(s *v1alpha1.VPCSite) { s.Spec.State = "Standby" }, false},
	} {
		x, _ := demotedWorld(t)
		delete(x.peerStore.objs, "heartbeat/prod.json") // no beat: nothing but the operator decides
		cur := &v1alpha1.VPCSite{}
		if err := x.r.Get(context.Background(), types.NamespacedName{Name: x.name}, cur); err != nil {
			t.Fatal(err)
		}
		c.change(cur)
		if err := x.r.Update(context.Background(), cur); err != nil {
			t.Fatal(err)
		}
		x.w.now = x.w.now.Add(time.Minute)
		_, got := x.pass(t)
		if got.Status.Heartbeat.Demoted != c.demote {
			t.Errorf("%s: demoted = %v, want %v", c.name, got.Status.Heartbeat.Demoted, c.demote)
		}
	}
}

// With the heartbeat off, nothing changes and nothing is published.
func TestHeartbeat_OffMeansNoStatusAndNoPublish(t *testing.T) {
	site, w := liveSite(2)
	h := newHarness(t, site, w)
	_, got := h.pass(t)
	if got.Status.Heartbeat != nil {
		t.Fatalf("heartbeat status %+v with the heartbeat off", got.Status.Heartbeat)
	}
}

// The next look is never later than the interval, so a beat is not missed.
func TestHeartbeat_RequeuesWithinTheInterval(t *testing.T) {
	site, w := liveSite(2)
	x := hbHarness(t, site, w)
	res, _ := x.pass(t)
	if res.RequeueAfter <= 0 || res.RequeueAfter > 30*time.Second {
		t.Fatalf("requeue %v, want within 30 s", res.RequeueAfter)
	}
}

func metav1Time(t time.Time) metav1.Time { return metav1.NewTime(t) }

func hbEnv(over map[string]string) func(string) string {
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	m := map[string]string{
		"SITE_HEARTBEAT_PEER":            "prod",
		"SITE_HEARTBEAT_ENDPOINT":        "https://s3.eu-de.cloud-object-storage.appdomain.cloud",
		"SITE_HEARTBEAT_BUCKET":          "hb-dr",
		"SITE_HEARTBEAT_PEER_BUCKET":     "hb-prod",
		"SITE_HEARTBEAT_PEER_PUBLIC_KEY": base64.StdEncoding.EncodeToString(pub),
		"SITE_HEARTBEAT_SIGNING_KEY":     base64.StdEncoding.EncodeToString(priv),
		"SITE_HEARTBEAT_COS_API_KEY":     "key",
	}
	for k, v := range over {
		m[k] = v
	}
	return func(k string) string { return m[k] }
}

func TestHeartbeatFromEnv_OffWithoutAPeer(t *testing.T) {
	h, err := HeartbeatFromEnv(hbEnv(map[string]string{"SITE_HEARTBEAT_PEER": ""}))
	if h != nil || err != nil {
		t.Fatalf("got %v, %v; want off with no error", h, err)
	}
}

func TestHeartbeatFromEnv_ReadsEverythingAndDefaultsTheTimes(t *testing.T) {
	h, err := HeartbeatFromEnv(hbEnv(nil))
	if err != nil || h == nil {
		t.Fatalf("got %v, %v", h, err)
	}
	if h.PeerSite != "prod" || h.Interval != 30*time.Second || h.TTL != 2*time.Minute {
		t.Errorf("peer %q interval %v ttl %v", h.PeerSite, h.Interval, h.TTL)
	}
	h, err = HeartbeatFromEnv(hbEnv(map[string]string{"SITE_HEARTBEAT_INTERVAL_SECONDS": "10", "SITE_HEARTBEAT_TTL_SECONDS": "60"}))
	if err != nil || h.Interval != 10*time.Second || h.TTL != time.Minute {
		t.Errorf("interval/ttl not read: %v %+v", err, h)
	}
}

// A half-set heartbeat is an error, never a silent "off": the admin believes
// the protection is on.
func TestHeartbeatFromEnv_RefusesWhatIsIncomplete(t *testing.T) {
	for _, bad := range []map[string]string{
		{"SITE_HEARTBEAT_ENDPOINT": ""},
		{"SITE_HEARTBEAT_ENDPOINT": "http://insecure.example.com"},
		{"SITE_HEARTBEAT_BUCKET": ""},
		{"SITE_HEARTBEAT_PEER_BUCKET": ""},
		{"SITE_HEARTBEAT_PEER_BUCKET": "hb-dr"}, // one bucket for both sites: each site could write the other's beat
		{"SITE_HEARTBEAT_COS_API_KEY": ""},
		{"SITE_HEARTBEAT_SIGNING_KEY": "nope"},
		{"SITE_HEARTBEAT_PEER_PUBLIC_KEY": "nope"},
		{"SITE_HEARTBEAT_INTERVAL_SECONDS": "0"},
		{"SITE_HEARTBEAT_INTERVAL_SECONDS": "abc"},
		{"SITE_HEARTBEAT_INTERVAL_SECONDS": "60", "SITE_HEARTBEAT_TTL_SECONDS": "60"},
	} {
		if h, err := HeartbeatFromEnv(hbEnv(bad)); err == nil {
			t.Errorf("%v accepted: %+v", bad, h)
		}
	}
}
