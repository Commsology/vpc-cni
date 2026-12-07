package traceflow

import (
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

var table = vpc.RoutingTable{ID: "rt-1", Name: "main"}

func TestRoute_LongestPrefix(t *testing.T) {
	routes := []vpc.Route{
		{Name: "wide", Destination: "10.0.0.0/8", Action: "deliver", NextHop: "10.9.0.1", Zone: "eu-de-1"},
		{Name: "narrow", Destination: "10.1.0.0/16", Action: "deliver", NextHop: "10.9.0.2", Zone: "eu-de-1"},
	}
	r, ok := LookupRoute(routes, "eu-de-1", "10.1.2.3")
	if !ok || r.Name != "narrow" {
		t.Fatalf("got %+v %v", r, ok)
	}
}

func TestRoute_TieGoesToLowerPriority(t *testing.T) {
	routes := []vpc.Route{
		{Name: "p5", Destination: "10.1.0.0/16", Action: "deliver", Zone: "eu-de-1", Priority: 5},
		{Name: "p1", Destination: "10.1.0.0/16", Action: "deliver", Zone: "eu-de-1", Priority: 1},
	}
	if r, _ := LookupRoute(routes, "eu-de-1", "10.1.2.3"); r.Name != "p1" {
		t.Fatalf("got %s", r.Name)
	}
}

func TestRoute_ZoneOnly(t *testing.T) {
	routes := []vpc.Route{{Name: "other", Destination: "10.1.0.0/16", Action: "drop", Zone: "eu-de-2"}}
	if _, ok := LookupRoute(routes, "eu-de-1", "10.1.2.3"); ok {
		t.Fatal("a route of another zone matched")
	}
}

func TestRoute_DropDenies(t *testing.T) {
	r := vpc.Route{Name: "blackhole", Destination: "10.1.2.3/32", Action: "drop"}
	h := RouteHop(table, r, true, "10.1.2.3")
	if h.Decision != Deny || h.Rule != "blackhole" || h.Kind != "route" {
		t.Fatalf("hop %+v", h)
	}
}

func TestRoute_DeliverNamesNextHop(t *testing.T) {
	r := vpc.Route{Name: "via-gw", Destination: "10.1.0.0/16", Action: "deliver", NextHop: "10.9.0.2"}
	h := RouteHop(table, r, true, "10.1.2.3")
	if h.Decision != Forward || !strings.Contains(h.Reason, "10.9.0.2") {
		t.Fatalf("hop %+v", h)
	}
}

func TestRoute_NoneIsSystemRoute(t *testing.T) {
	h := RouteHop(table, vpc.Route{}, false, "10.1.2.3")
	if h.Decision != Forward || !strings.Contains(h.Reason, "system route") {
		t.Fatalf("hop %+v", h)
	}
}
