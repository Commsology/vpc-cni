package loadbalancer

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// spec is a valid private HTTP load balancer with one pool "web".
func spec() v1alpha1.VPCLoadBalancerSpec {
	return v1alpha1.VPCLoadBalancerSpec{
		Exposure:  "vpc",
		Engine:    "auto",
		Placement: v1alpha1.LBPlacement{Network: "vlan322"},
		Listeners: []v1alpha1.LBListener{{Name: "http", Protocol: "http", Port: 80, Pool: "web"}},
		Pools: []v1alpha1.LBPool{{
			Name: "web", Protocol: "http",
			Members: v1alpha1.LBMembers{
				Selector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}},
				Network:  "vlan322", Port: 8080,
			},
			Monitor: v1alpha1.LBMonitor{Type: "http", Path: "/health"},
		}},
	}
}
