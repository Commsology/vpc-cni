package networkgateway

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/dnssvcs"
)

const pubOwner = "vpc-cni-lite:c1:ns/gw"

func zoneWith(recs ...dnssvcs.Record) *dnssvcs.MockClient {
	m := &dnssvcs.MockClient{Zone: "z.internal", Records: map[string]dnssvcs.Record{}}
	for _, r := range recs {
		m.Records[r.ID] = r
	}
	return m
}

func aRecords(m *dnssvcs.MockClient) []string {
	var out []string
	for _, r := range m.Records {
		if r.Type == "A" {
			out = append(out, r.Name+"="+r.Content)
		}
	}
	sort.Strings(out)
	return out
}

func owned(id, host, tag string) dnssvcs.Record {
	return dnssvcs.Record{ID: id, Type: "TXT", Name: dnsOwnerPrefix + host + ".z.internal", Content: tag, TTL: 60}
}

func TestSyncVMNames_CreatesOwnerThenAddress(t *testing.T) {
	m := zoneWith()
	res, err := syncVMNames(context.Background(), m, "i", "z", pubOwner, map[string]string{"vm1": "10.0.0.5"})
	if err != nil || len(res.Conflicts) != 0 {
		t.Fatalf("res %+v err %v", res, err)
	}
	if got := strings.Join(aRecords(m), ","); got != "vm1.z.internal=10.0.0.5" {
		t.Errorf("A records %s", got)
	}
	if len(m.Calls) != 2 || !strings.HasPrefix(m.Calls[0], "create TXT "+dnsOwnerPrefix+"vm1") || !strings.HasPrefix(m.Calls[1], "create A vm1") {
		t.Errorf("owner record must come first: %v", m.Calls)
	}
}

func TestSyncVMNames_NoChangeNoWrites(t *testing.T) {
	m := zoneWith(
		dnssvcs.Record{ID: "A:1", Type: "A", Name: "vm1.z.internal", Content: "10.0.0.5", TTL: 60},
		owned("TXT:1", "vm1", pubOwner),
	)
	if _, err := syncVMNames(context.Background(), m, "i", "z", pubOwner, map[string]string{"vm1": "10.0.0.5"}); err != nil {
		t.Fatal(err)
	}
	if len(m.Calls) != 0 {
		t.Errorf("writes on an unchanged zone: %v", m.Calls)
	}
}

func TestSyncVMNames_ChangedAddressIsUpdated(t *testing.T) {
	m := zoneWith(
		dnssvcs.Record{ID: "A:1", Type: "A", Name: "vm1.z.internal", Content: "10.0.0.5", TTL: 60},
		owned("TXT:1", "vm1", pubOwner),
	)
	if _, err := syncVMNames(context.Background(), m, "i", "z", pubOwner, map[string]string{"vm1": "10.0.0.9"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(aRecords(m), ","); got != "vm1.z.internal=10.0.0.9" || len(m.Calls) != 1 {
		t.Errorf("A %s calls %v", got, m.Calls)
	}
}

func TestSyncVMNames_NeverTouchesARecordItDidNotMake(t *testing.T) {
	m := zoneWith(dnssvcs.Record{ID: "A:1", Type: "A", Name: "vm1.z.internal", Content: "192.0.2.1", TTL: 60})
	res, err := syncVMNames(context.Background(), m, "i", "z", pubOwner, map[string]string{"vm1": "10.0.0.5"})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Calls) != 0 || len(res.Conflicts) != 1 || res.Conflicts[0] != "vm1" {
		t.Errorf("calls %v conflicts %v", m.Calls, res.Conflicts)
	}
}

func TestSyncVMNames_NeverTouchesAnotherGatewaysRecord(t *testing.T) {
	m := zoneWith(
		dnssvcs.Record{ID: "A:1", Type: "A", Name: "vm1.z.internal", Content: "10.0.0.5", TTL: 60},
		owned("TXT:1", "vm1", "vpc-cni-lite:c1:ns/other"),
	)
	res, _ := syncVMNames(context.Background(), m, "i", "z", pubOwner, nil)
	if len(m.Calls) != 0 || len(res.Conflicts) != 0 {
		t.Errorf("another gateway's records are not ours: calls %v", m.Calls)
	}
}

func TestSyncVMNames_RemovesOwnedNamesNoLongerWanted(t *testing.T) {
	m := zoneWith(
		dnssvcs.Record{ID: "A:1", Type: "A", Name: "gone.z.internal", Content: "10.0.0.5", TTL: 60},
		owned("TXT:1", "gone", pubOwner),
		dnssvcs.Record{ID: "A:2", Type: "A", Name: "keep.z.internal", Content: "10.0.0.6", TTL: 60},
	)
	if _, err := syncVMNames(context.Background(), m, "i", "z", pubOwner, nil); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(aRecords(m), ","); got != "keep.z.internal=10.0.0.6" {
		t.Errorf("A records %s", got)
	}
	if _, left := m.Records["TXT:1"]; left {
		t.Errorf("owner record left behind")
	}
	if m.Calls[0] != "delete A:1" {
		t.Errorf("address goes before its owner record: %v", m.Calls)
	}
}

func TestSyncVMNames_OwnerWithoutAddressIsRepaired(t *testing.T) {
	m := zoneWith(owned("TXT:1", "vm1", pubOwner))
	if _, err := syncVMNames(context.Background(), m, "i", "z", pubOwner, map[string]string{"vm1": "10.0.0.5"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(aRecords(m), ","); got != "vm1.z.internal=10.0.0.5" {
		t.Errorf("A records %s", got)
	}
}

func TestSyncVMNames_ErrorIsReturned(t *testing.T) {
	m := zoneWith()
	m.Err = errors.New("boom")
	if _, err := syncVMNames(context.Background(), m, "i", "z", pubOwner, map[string]string{"vm1": "10.0.0.5"}); err == nil {
		t.Errorf("expected an error")
	}
}

func TestPublishedNames(t *testing.T) {
	got := publishedNames(map[string][]binding{
		"net1": {{Hostname: "vm-b", IP: "10.0.0.2"}, {Hostname: "", IP: "10.0.0.3"}, {Hostname: "has.dot", IP: "10.0.0.4"}, {Hostname: "Bad_Name", IP: "10.0.0.7"}},
		"net2": {{Hostname: "vm-b", IP: "10.1.0.2"}, {Hostname: "vm-c", IP: "10.1.0.3"}},
	})
	if len(got) != 2 || got["vm-b"] != "10.0.0.2" || got["vm-c"] != "10.1.0.3" {
		t.Errorf("got %v (first network wins; only valid single labels)", got)
	}
}

func publishGW(p *v1alpha1.DNSPublish) *v1alpha1.VPCNetworkGateway {
	return &v1alpha1.VPCNetworkGateway{
		ObjectMeta: metav1.ObjectMeta{Name: "gw", Namespace: "ns"},
		Spec:       v1alpha1.VPCNetworkGatewaySpec{DNS: &v1alpha1.GatewayDNS{Publish: p}},
	}
}

func TestPublishDNS_WritesAndRecordsTheZone(t *testing.T) {
	m := zoneWith()
	r := &Reconciler{DNSPublisher: m, ClusterID: "c1", DNSPublishAllow: []string{"i/z"}}
	gw := publishGW(&v1alpha1.DNSPublish{InstanceID: "i", ZoneID: "z"})
	if err := r.publishDNS(context.Background(), gw, map[string]string{"vm1": "10.0.0.5"}); err != nil {
		t.Fatal(err)
	}
	if gw.Status.PublishedDNS == nil || gw.Status.PublishedDNS.ZoneID != "z" {
		t.Errorf("status %+v", gw.Status.PublishedDNS)
	}
	c := meta.FindStatusCondition(gw.Status.Conditions, "DNSPublished")
	if c == nil || c.Status != metav1.ConditionTrue {
		t.Errorf("condition %+v", c)
	}
}

func TestPublishDNS_ZoneChangeCleansTheOldZone(t *testing.T) {
	m := zoneWith(
		dnssvcs.Record{ID: "A:1", Type: "A", Name: "vm1.z.internal", Content: "10.0.0.5", TTL: 60},
		owned("TXT:1", "vm1", "vpc-cni-lite:c1:ns/gw"),
	)
	r := &Reconciler{DNSPublisher: m, ClusterID: "c1"}
	gw := publishGW(nil)
	gw.Status.PublishedDNS = &v1alpha1.DNSPublish{InstanceID: "i", ZoneID: "z"}
	if err := r.publishDNS(context.Background(), gw, map[string]string{"vm1": "10.0.0.5"}); err != nil {
		t.Fatal(err)
	}
	if len(m.Records) != 0 || gw.Status.PublishedDNS != nil {
		t.Errorf("records %v status %v", m.Records, gw.Status.PublishedDNS)
	}
	if meta.FindStatusCondition(gw.Status.Conditions, "DNSPublished") != nil {
		t.Errorf("condition should be gone")
	}
}

func TestPublishDNS_FailureIsAConditionNotAStop(t *testing.T) {
	m := zoneWith()
	m.Err = errors.New("403 forbidden")
	r := &Reconciler{DNSPublisher: m, ClusterID: "c1", DNSPublishAllow: []string{"i/z"}}
	gw := publishGW(&v1alpha1.DNSPublish{InstanceID: "i", ZoneID: "z"})
	if err := r.publishDNS(context.Background(), gw, map[string]string{"vm1": "10.0.0.5"}); err == nil {
		t.Fatal("expected the error back, for a sooner retry")
	}
	c := meta.FindStatusCondition(gw.Status.Conditions, "DNSPublished")
	if c == nil || c.Status != metav1.ConditionFalse || !strings.Contains(c.Message, "403") {
		t.Errorf("condition %+v", c)
	}
}

func TestPublishDNS_NothingConfiguredDoesNothing(t *testing.T) {
	r := &Reconciler{ClusterID: "c1"}
	gw := publishGW(nil)
	if err := r.publishDNS(context.Background(), gw, map[string]string{"vm1": "10.0.0.5"}); err != nil || len(gw.Status.Conditions) != 0 {
		t.Errorf("err %v conditions %v", err, gw.Status.Conditions)
	}
}

func TestPublishDNS_ZoneNotOnTheAllowlistIsForbidden(t *testing.T) {
	m := zoneWith()
	r := &Reconciler{DNSPublisher: m, ClusterID: "c1", DNSPublishAllow: []string{"i-ok/z-ok"}}
	gw := publishGW(&v1alpha1.DNSPublish{InstanceID: "i-other", ZoneID: "z-other"})
	if err := r.publishDNS(context.Background(), gw, map[string]string{"vm1": "10.0.0.5"}); err == nil {
		t.Fatal("expected an error")
	}
	c := meta.FindStatusCondition(gw.Status.Conditions, "DNSPublished")
	if c == nil || c.Status != metav1.ConditionFalse || c.Reason != "Forbidden" {
		t.Errorf("condition %+v", c)
	}
	if len(m.Calls) != 0 || m.Listed != 0 {
		t.Errorf("no call may reach DNS Services: writes %v lists %d", m.Calls, m.Listed)
	}
	if gw.Status.PublishedDNS != nil {
		t.Errorf("a forbidden zone must not be recorded as published")
	}
}

func TestPublishDNS_EmptyAllowlistForbidsEverything(t *testing.T) {
	m := zoneWith()
	r := &Reconciler{DNSPublisher: m, ClusterID: "c1"}
	gw := publishGW(&v1alpha1.DNSPublish{InstanceID: "i", ZoneID: "z"})
	_ = r.publishDNS(context.Background(), gw, map[string]string{"vm1": "10.0.0.5"})
	if c := meta.FindStatusCondition(gw.Status.Conditions, "DNSPublished"); c == nil || c.Reason != "Forbidden" || len(m.Calls) != 0 {
		t.Errorf("condition %+v calls %v", c, m.Calls)
	}
}

func TestPublishDNS_ZoneRemovedFromAllowlistCleansItsOwnRecords(t *testing.T) {
	m := zoneWith(
		dnssvcs.Record{ID: "A:1", Type: "A", Name: "vm1.z.internal", Content: "10.0.0.5", TTL: 60},
		owned("TXT:1", "vm1", "vpc-cni-lite:c1:ns/gw"),
		dnssvcs.Record{ID: "A:2", Type: "A", Name: "other.z.internal", Content: "192.0.2.1", TTL: 60},
	)
	r := &Reconciler{DNSPublisher: m, ClusterID: "c1", DNSPublishAllow: []string{"x/y"}}
	zone := &v1alpha1.DNSPublish{InstanceID: "i", ZoneID: "z"}
	gw := publishGW(zone.DeepCopy())
	gw.Status.PublishedDNS = zone.DeepCopy()
	if err := r.publishDNS(context.Background(), gw, map[string]string{"vm1": "10.0.0.5"}); err == nil {
		t.Fatal("expected Forbidden")
	}
	if _, left := m.Records["A:1"]; left || len(m.Records) != 1 {
		t.Errorf("only this gateway's records go: %v", m.Records)
	}
	if gw.Status.PublishedDNS != nil {
		t.Errorf("status kept after a clean removal")
	}
	if c := meta.FindStatusCondition(gw.Status.Conditions, "DNSPublished"); c == nil || c.Reason != "Forbidden" {
		t.Errorf("condition %+v", c)
	}
}

func TestPublishDNS_FailedCleanupKeepsTheStatusToRetry(t *testing.T) {
	m := zoneWith()
	m.Err = errors.New("503")
	r := &Reconciler{DNSPublisher: m, ClusterID: "c1", DNSPublishAllow: []string{"x/y"}}
	zone := &v1alpha1.DNSPublish{InstanceID: "i", ZoneID: "z"}
	gw := publishGW(zone.DeepCopy())
	gw.Status.PublishedDNS = zone.DeepCopy()
	if err := r.publishDNS(context.Background(), gw, nil); err == nil {
		t.Fatal("expected an error")
	}
	if gw.Status.PublishedDNS == nil {
		t.Errorf("status must stay so the cleanup retries")
	}
}
