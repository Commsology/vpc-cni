package vpcsite

import (
	"context"
	"errors"
	"strings"
	"testing"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// vpnWorld is a VPC with one VPN gateway and the connections the test sets.
func vpnWorld(conns ...vpc.VPNConnection) *vpc.MockClient {
	m := vpc.NewMockClient()
	m.ListVPNGatewaysFn = func(context.Context) ([]vpc.VPNGateway, error) {
		return []vpc.VPNGateway{{ID: "gw-1"}}, nil
	}
	m.ListVPNConnectionsFn = func(context.Context, string) ([]vpc.VPNConnection, error) { return conns, nil }
	return m
}

func backupSite(ids ...string) *v1alpha1.VPCSite {
	s := siteObj("dr", "Standby", 1)
	s.Spec.Link.VPNConnectionIDs = ids
	return s
}

func TestBackup_ReportsEveryNamedConnection(t *testing.T) {
	h := newHarness(t, backupSite("vc-1", "vc-2"), newWorld())
	h.r.VPN = vpnWorld(vpc.VPNConnection{ID: "vc-1", Status: "up"}, vpc.VPNConnection{ID: "vc-2", Status: "up"}, vpc.VPNConnection{ID: "other", Status: "down"})
	_, got := h.pass(t)
	b := got.Status.Link.Backup
	if b == nil || !b.Up || len(b.Connections) != 2 {
		t.Fatalf("backup = %+v, want up with the two named connections", b)
	}
	for _, c := range b.Connections {
		if c.Status != "up" {
			t.Errorf("connection %s is %s, want up", c.ID, c.Status)
		}
	}
}

func TestBackup_OneConnectionDownIsNotUp(t *testing.T) {
	h := newHarness(t, backupSite("vc-1", "vc-2"), newWorld())
	h.r.VPN = vpnWorld(vpc.VPNConnection{ID: "vc-1", Status: "up"}, vpc.VPNConnection{ID: "vc-2", Status: "down"})
	_, got := h.pass(t)
	if b := got.Status.Link.Backup; b == nil || b.Up {
		t.Fatalf("backup = %+v, want not up when one connection is down", b)
	}
}

func TestBackup_UnknownIDIsReportedMissing(t *testing.T) {
	h := newHarness(t, backupSite("vc-gone"), newWorld())
	h.r.VPN = vpnWorld(vpc.VPNConnection{ID: "vc-1", Status: "up"})
	_, got := h.pass(t)
	b := got.Status.Link.Backup
	if b == nil || b.Up || len(b.Connections) != 1 || b.Connections[0].Status != "missing" {
		t.Fatalf("backup = %+v, want one connection with status missing", b)
	}
}

func TestBackup_NoneConfiguredNoStatus(t *testing.T) {
	h := newHarness(t, backupSite(), newWorld())
	h.r.VPN = vpnWorld()
	_, got := h.pass(t)
	if got.Status.Link.Backup != nil {
		t.Fatalf("backup = %+v, want none when no connection is named", got.Status.Link.Backup)
	}
}

// A VPN read that fails must not hold the site: the backup is only a report.
func TestBackup_ReadErrorDoesNotBlock(t *testing.T) {
	h := newHarness(t, backupSite("vc-1"), newWorld())
	m := vpc.NewMockClient()
	m.ListVPNGatewaysFn = func(context.Context) ([]vpc.VPNGateway, error) { return nil, errors.New("api busy") }
	h.r.VPN = m
	_, got := h.pass(t)
	if got.Status.Phase == "Blocked" {
		t.Fatalf("a failed VPN read blocked the site: %v", got.Status.Readiness)
	}
	b := got.Status.Link.Backup
	if b == nil || b.Up || !strings.Contains(b.Message, "api busy") {
		t.Fatalf("backup = %+v, want not up with the error in the message", b)
	}
}

func TestBackup_NoVPNClientIsReported(t *testing.T) {
	h := newHarness(t, backupSite("vc-1"), newWorld())
	h.r.VPN = nil
	_, got := h.pass(t)
	if b := got.Status.Link.Backup; b == nil || b.Up || b.Message == "" {
		t.Fatalf("backup = %+v, want not up with a message", b)
	}
}

func linkDown(w *world) {
	w.peerDown = true
}

func hasWarning(s *v1alpha1.VPCSite, sub string) bool {
	for _, w := range s.Status.Warnings {
		if strings.Contains(w, sub) {
			return true
		}
	}
	return false
}

func TestBackup_LinkDownAndBackupUpSaysSo(t *testing.T) {
	w := newWorld()
	linkDown(w)
	h := newHarness(t, backupSite("vc-1"), w)
	h.r.VPN = vpnWorld(vpc.VPNConnection{ID: "vc-1", Status: "up"})
	_, got := h.pass(t)
	if !hasWarning(got, "Transit Gateway link is down; the VPN backup is up") {
		t.Fatalf("warnings %v, want the backup is up", got.Status.Warnings)
	}
}

func TestBackup_LinkDownAndBackupDownSaysBoth(t *testing.T) {
	w := newWorld()
	linkDown(w)
	h := newHarness(t, backupSite("vc-1"), w)
	h.r.VPN = vpnWorld(vpc.VPNConnection{ID: "vc-1", Status: "down"})
	_, got := h.pass(t)
	if !hasWarning(got, "Transit Gateway link is down and the VPN backup is not up") {
		t.Fatalf("warnings %v, want both down", got.Status.Warnings)
	}
}

func TestBackup_LinkHealthyNoBackupWarning(t *testing.T) {
	h := newHarness(t, backupSite("vc-1"), newWorld())
	h.r.VPN = vpnWorld(vpc.VPNConnection{ID: "vc-1", Status: "down"})
	_, got := h.pass(t)
	if hasWarning(got, "VPN backup") {
		t.Fatalf("warnings %v, want none while the link is healthy", got.Status.Warnings)
	}
}

// The backup never changes the filters: only a report.
func TestBackup_NeverChangesTheLink(t *testing.T) {
	w := newWorld()
	linkDown(w)
	h := newHarness(t, backupSite("vc-1"), w)
	h.r.VPN = vpnWorld(vpc.VPNConnection{ID: "vc-1", Status: "up"})
	before := len(h.writes())
	h.pass(t)
	for _, c := range h.writes()[before:] {
		if strings.Contains(c, "Delete") {
			t.Errorf("the backup caused %s", c)
		}
	}
}
