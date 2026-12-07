//go:build integration

package integration

import (
	"context"
	"testing"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/dnssvcs"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// TestDNSServicesRecordRoundTrip publishes a name to a DNS Services private
// zone, changes its address, and removes it.
// Requires IBMCLOUD_API_KEY, DNS_INSTANCE_ID and DNS_ZONE_ID. The key's identity
// needs the Writer role on the instance.
func TestDNSServicesRecordRoundTrip(t *testing.T) {
	key := requireEnv(t, "IBMCLOUD_API_KEY")
	inst, zone := requireEnv(t, "DNS_INSTANCE_ID"), requireEnv(t, "DNS_ZONE_ID")
	c := dnssvcs.New(dnssvcs.Config{TokenSource: vpc.NewIAMTokenSource(key)})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	rec, err := c.CreateRecord(ctx, inst, zone, dnssvcs.Record{Name: "integration-test", Type: "A", Content: "192.0.2.10", TTL: 60})
	if err != nil {
		t.Fatalf("CreateRecord: %v", err)
	}
	defer func() {
		if err := c.DeleteRecord(ctx, inst, zone, rec.ID); err != nil {
			t.Errorf("DeleteRecord: %v", err)
		}
	}()
	if _, err := c.UpdateRecord(ctx, inst, zone, dnssvcs.Record{ID: rec.ID, Name: "integration-test", Type: "A", Content: "192.0.2.11", TTL: 120}); err != nil {
		t.Fatalf("UpdateRecord: %v", err)
	}
	recs, err := c.ListRecords(ctx, inst, zone, "A")
	if err != nil {
		t.Fatalf("ListRecords: %v", err)
	}
	for _, r := range recs {
		if r.ID == rec.ID {
			if r.Content != "192.0.2.11" || r.TTL != 120 {
				t.Errorf("after update: %+v", r)
			}
			return
		}
	}
	t.Errorf("record %s not listed", rec.ID)
}

// TestDNSServicesTXTOwnerRecord checks that an underscore name and a TXT value
// are accepted, which the operator's owner record depends on.
func TestDNSServicesTXTOwnerRecord(t *testing.T) {
	key := requireEnv(t, "IBMCLOUD_API_KEY")
	inst, zone := requireEnv(t, "DNS_INSTANCE_ID"), requireEnv(t, "DNS_ZONE_ID")
	c := dnssvcs.New(dnssvcs.Config{TokenSource: vpc.NewIAMTokenSource(key)})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	const tag = "vpc-cni-lite:c1:ns/gw"
	rec, err := c.CreateRecord(ctx, inst, zone, dnssvcs.Record{Name: "_vpc-cni-owner.integration-test", Type: "TXT", Content: tag, TTL: 60})
	if err != nil {
		t.Fatalf("CreateRecord: %v", err)
	}
	defer func() { _ = c.DeleteRecord(ctx, inst, zone, rec.ID) }()
	recs, err := c.ListRecords(ctx, inst, zone, "TXT")
	if err != nil {
		t.Fatalf("ListRecords: %v", err)
	}
	for _, r := range recs {
		if r.ID == rec.ID && r.Content == tag {
			return
		}
	}
	t.Errorf("owner record not read back with its content; got %+v", recs)
}
