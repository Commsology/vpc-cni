package networkgateway

import (
	"context"
	"testing"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// segmentFinisherAt returns a rig mid-failover at epoch 4, stage Segment, with
// member 1 active, and the gateway as this pass read it.
func segmentFinisherAt(t *testing.T) (*haFailoverRig, *v1alpha1.VPCNetworkGateway) {
	rig := newFailoverRig(t)
	rig.r.Now = guardNow
	gw := rig.load(t)
	ha := gw.Status.HighAvailability
	ha.Epoch, ha.ActiveMember, ha.FailoverStage = 4, 1, "Segment"
	ha.Members[0].Role, ha.Members[1].Role = "Down", "Active"
	if err := rig.cl.Status().Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	return rig, rig.load(t)
}

// A finisher whose epoch is already out of date must not tell the member to
// become active.
func TestEpochGuard_SegmentFinisherSupersededBeforeSetRoleOrdersNothing(t *testing.T) {
	rig, gw := segmentFinisherAt(t)
	supersede(t, rig)
	res, err := rig.r.finishFailover(context.Background(), gw)
	if err != nil {
		t.Fatalf("a superseded finisher stops quietly: %v", err)
	}
	if res.RequeueAfter == 0 {
		t.Error("it should look again on the next beat")
	}
	if p := rig.members.promotions(); len(p) != 0 {
		t.Errorf("no SetRole(active) from a superseded finisher: %+v", p)
	}
	if ha := rig.status(t).Status.HighAvailability; ha.Epoch != 5 || ha.FailoverStage != "Segment" {
		t.Errorf("the stale finisher must not touch status: %+v", ha)
	}
}

// supersedingMembers moves the roles on to the next epoch while SetRole runs.
type supersedingMembers struct {
	MemberClient
	onSetRole func()
}

func (s supersedingMembers) SetRole(ctx context.Context, ip, role string, epoch int64) (bool, error) {
	ok, err := s.MemberClient.SetRole(ctx, ip, role, epoch)
	if role == "active" && s.onSetRole != nil {
		s.onSetRole()
	}
	return ok, err
}

// If another replica moves the roles on during SetRole, the finisher's status
// write conflicts. That is a quiet stop, not an error.
func TestEpochGuard_SegmentFinisherSupersededDuringSetRoleReturnsNoError(t *testing.T) {
	rig, gw := segmentFinisherAt(t)
	rig.r.MemberClient = supersedingMembers{MemberClient: rig.members, onSetRole: func() { supersede(t, rig) }}
	res, err := rig.r.finishFailover(context.Background(), gw)
	if err != nil {
		t.Fatalf("a status conflict after SetRole is a quiet stop: %v", err)
	}
	if res.RequeueAfter == 0 {
		t.Error("it should look again on the next beat")
	}
	if ha := rig.status(t).Status.HighAvailability; ha.Epoch != 5 || ha.FailoverStage != "Segment" {
		t.Errorf("the stale finisher must not overwrite status: %+v", ha)
	}
	if len(rig.fipTo) != 0 || len(rig.moved) != 0 {
		t.Errorf("no VPC write: fip %v routes %v", rig.fipTo, rig.moved)
	}
}
