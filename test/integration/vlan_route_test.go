//go:build integration

package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// TestVLANAttachmentRoundTrip creates a VLAN attachment on a bare metal server,
// lists it, and deletes it.
// Requires IBMCLOUD_API_KEY, VPC_REGION, VPC_SUBNET_ID and BM_SERVER_ID (a bare
// metal server in the customer's VPC) and, optionally, BM_VLAN_ID (default 3999).
// A ROVS cluster has no bare metal servers in the customer account, so the test
// skips there.
func TestVLANAttachmentRoundTrip(t *testing.T) {
	client := newIntegrationClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	bm := requireEnv(t, "BM_SERVER_ID")
	subnetID := requireEnv(t, "VPC_SUBNET_ID")
	const vlanID = int64(3999)

	att, err := client.CreateVLANAttachment(ctx, vpc.CreateVLANAttachmentOptions{
		BMServerID: bm,
		Name:       fmt.Sprintf("integration-test-vla-%d", time.Now().UnixNano()),
		VLANID:     vlanID,
		SubnetID:   subnetID,
	})
	if err != nil {
		t.Fatalf("CreateVLANAttachment failed: %v", err)
	}
	defer func() {
		if err := client.DeleteVLANAttachment(ctx, bm, att.ID); err != nil {
			t.Errorf("DeleteVLANAttachment cleanup failed: %v", err)
		}
	}()

	list, err := client.ListVLANAttachments(ctx, bm)
	if err != nil {
		t.Fatalf("ListVLANAttachments failed: %v", err)
	}
	found := false
	for _, a := range list {
		if a.ID == att.ID {
			found = true
			if a.VLANID != vlanID {
				t.Errorf("listed VLAN ID = %d, want %d", a.VLANID, vlanID)
			}
		}
	}
	if !found {
		t.Errorf("attachment %s not in the list of %d attachments", att.ID, len(list))
	}
}

// TestVPCRouteRoundTrip creates a route in the VPC's default routing table, finds it
// in the list, moves its next hop, and deletes it.
// Requires IBMCLOUD_API_KEY, VPC_REGION, VPC_ID, VPC_ZONE and two unused addresses
// inside the VPC, VPC_ROUTE_NEXT_HOP and VPC_ROUTE_NEXT_HOP_2.
func TestVPCRouteRoundTrip(t *testing.T) {
	client := newIntegrationClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	vpcID := requireEnv(t, "VPC_ID")
	zone := requireEnv(t, "VPC_ZONE")
	hop1 := requireEnv(t, "VPC_ROUTE_NEXT_HOP")
	hop2 := requireEnv(t, "VPC_ROUTE_NEXT_HOP_2")

	tables, err := client.ListRoutingTables(ctx, vpcID)
	if err != nil {
		t.Fatalf("ListRoutingTables failed: %v", err)
	}
	var rt string
	for _, tb := range tables {
		if tb.IsDefault {
			rt = tb.ID
		}
	}
	if rt == "" {
		t.Fatal("the VPC has no default routing table")
	}

	route, err := client.CreateRoute(ctx, vpcID, rt, vpc.CreateRouteOptions{
		Name:        fmt.Sprintf("integration-test-%d", time.Now().UnixNano()%1_000_000_000),
		Destination: "192.0.2.0/24", // TEST-NET-1, never routed
		Action:      "deliver",
		NextHopIP:   hop1,
		Zone:        zone,
		ClusterID:   "integration-test",
	})
	if err != nil {
		t.Fatalf("CreateRoute failed: %v", err)
	}
	defer func() {
		if err := client.DeleteRoute(ctx, vpcID, rt, route.ID); err != nil {
			t.Errorf("DeleteRoute cleanup failed: %v", err)
		}
	}()
	if route.NextHop != hop1 {
		t.Errorf("created route next hop = %q, want %q", route.NextHop, hop1)
	}

	routes, err := client.ListRoutes(ctx, vpcID, rt)
	if err != nil {
		t.Fatalf("ListRoutes failed: %v", err)
	}
	found := false
	for _, r := range routes {
		if r.ID == route.ID {
			found = true
		}
	}
	if !found {
		t.Errorf("route %s not in the list of %d routes", route.ID, len(routes))
	}

	updated, err := client.UpdateRoute(ctx, vpcID, rt, route.ID, vpc.UpdateRouteOptions{NextHopIP: hop2})
	if err != nil {
		t.Fatalf("UpdateRoute failed: %v", err)
	}
	if updated.ID != route.ID {
		t.Errorf("update changed the route ID: %s -> %s", route.ID, updated.ID)
	}
	if updated.NextHop != hop2 {
		t.Errorf("updated next hop = %q, want %q", updated.NextHop, hop2)
	}
}
