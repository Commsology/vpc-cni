package loadbalancer

import (
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

func TestChooseEngine_Table(t *testing.T) {
	udpAt1 := "listeners[1]: UDP needs the gateway engine (a VPC load balancer cannot send UDP to LocalNet VMs)"
	cases := []struct {
		name    string
		edit    func(*v1alpha1.VPCLoadBalancerSpec)
		want    Engine
		wantErr string // exact text; "~x" means contains x
	}{
		{"all tcp", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners = []v1alpha1.LBListener{{Name: "a", Protocol: "tcp", Port: 5432, Pool: "web"}}
		}, EngineVPCALB, ""},
		{"http https tcp", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners = append(s.Listeners,
				v1alpha1.LBListener{Name: "b", Protocol: "https", Port: 443, Pool: "web"},
				v1alpha1.LBListener{Name: "c", Protocol: "tcp", Port: 5432, Pool: "web"})
		}, EngineVPCALB, ""},
		{"auto with udp", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Listeners = append(s.Listeners, v1alpha1.LBListener{Name: "dns", Protocol: "udp", Port: 53, Pool: "web"})
		}, EngineGateway, ""},
		{"public with udp and http", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Exposure = "public"
			s.Listeners = append(s.Listeners, v1alpha1.LBListener{Name: "dns", Protocol: "udp", Port: 53, Pool: "web"})
		}, EngineGateway, ""},
		{"vpc-alb with udp", func(s *v1alpha1.VPCLoadBalancerSpec) {
			s.Engine = "vpc-alb"
			s.Listeners = append(s.Listeners, v1alpha1.LBListener{Name: "dns", Protocol: "udp", Port: 53, Pool: "web"})
		}, "", udpAt1},
		{"public tcp", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Exposure = "public" }, EngineVPCALB, ""},
		{"segment", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Exposure = "segment" }, EngineGateway, ""},
		{"engine gateway with vpc", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Engine = "gateway" }, EngineGateway, ""},
		{"names a gateway", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Placement.Gateway = "gw1" }, EngineGateway, ""},
		{"segment with vpc-alb", func(s *v1alpha1.VPCLoadBalancerSpec) { s.Exposure = "segment"; s.Engine = "vpc-alb" }, "", "~engine"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := spec()
			c.edit(&s)
			got, err := ChooseEngine(s)
			switch {
			case c.wantErr == "":
				if err != nil || got != c.want {
					t.Errorf("got %q, %v; want %q", got, err, c.want)
				}
			case strings.HasPrefix(c.wantErr, "~"):
				if err == nil || !strings.Contains(err.Error(), c.wantErr[1:]) {
					t.Errorf("err = %v; want it to contain %q", err, c.wantErr[1:])
				}
			default:
				if err == nil || err.Error() != c.wantErr {
					t.Errorf("err = %v; want %q", err, c.wantErr)
				}
			}
		})
	}
}
