package networkgateway

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"k8s.io/apimachinery/pkg/types"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// Issue #140, run 3: the first failed probe was logged, then nothing for 37 s
// until the node was marked lost. Every beat that finds a member not answering
// must say so, with the miss count, so a stall in the count can be seen.
func TestHA_EveryBeatWithAFailingMemberIsLogged(t *testing.T) {
	rig := newFailoverRig(t)
	rig.members.health[ipA] = fmt.Errorf("connection refused")
	var lines []string
	ctx := logr.NewContext(context.Background(), funcr.New(func(prefix, args string) {
		lines = append(lines, args)
	}, funcr.Options{Verbosity: 0}))
	for i := 0; i < 2; i++ {
		gw := &v1alpha1.VPCNetworkGateway{}
		if err := rig.cl.Get(ctx, types.NamespacedName{Name: "gw", Namespace: "ns"}, gw); err != nil {
			t.Fatal(err)
		}
		if _, err := rig.r.reconcileHA(ctx, gw); err != nil {
			t.Fatal(err)
		}
	}
	var beats []string
	for _, l := range lines {
		if strings.Contains(l, "Heartbeat found a member not answering") {
			beats = append(beats, l)
		}
	}
	if len(beats) != 2 {
		t.Fatalf("want one log line per beat (2), got %d: %v", len(beats), lines)
	}
	if !strings.Contains(beats[1], `"misses"=2`) {
		t.Errorf("second line should show 2 misses: %s", beats[1])
	}
}

// A gateway whose last beat has not finished is skipped. That skip must be
// visible: a beat stuck for 30 s was one of the ways #140 could lose time.
func TestHeartbeat_SkippedBecauseBusyIsLogged(t *testing.T) {
	rig := newFailoverRig(t)
	hb := &Heartbeat{R: rig.r}
	hb.busy = map[string]bool{"ns/gw": true}
	hb.last = map[string]time.Time{}
	var lines []string
	ctx := logr.NewContext(context.Background(), funcr.New(func(prefix, args string) {
		lines = append(lines, args)
	}, funcr.Options{}))
	hb.Tick(ctx)
	for _, l := range lines {
		if strings.Contains(l, "Heartbeat skipped, the last beat is still running") && strings.Contains(l, "ns/gw") {
			return
		}
	}
	t.Fatalf("no skip line logged: %v", lines)
}
