// Package loadbalancer holds the logic of VPCLoadBalancer that needs no API
// calls: checks, engine choice, the generated VPC name, members and the
// desired VPC objects.
package loadbalancer

import (
	"errors"
	"fmt"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// Engine is the data plane that serves a load balancer.
type Engine string

const (
	EngineVPCALB  Engine = "vpc-alb"
	EngineGateway Engine = "gateway"
)

// IsGateway says whether the spec asks for the gateway engine: by name, by
// naming a gateway, by exposure segment, or by a UDP listener, unless the VPC
// engine is named.
func IsGateway(spec v1alpha1.VPCLoadBalancerSpec) bool {
	if spec.Engine == string(EngineVPCALB) {
		return false
	}
	if spec.Engine == string(EngineGateway) || spec.Exposure == "segment" || spec.Placement.Gateway != "" {
		return true
	}
	for _, l := range spec.Listeners {
		if l.Protocol == "udp" {
			return true
		}
	}
	return false
}

// ChooseEngine picks the data plane. public and vpc exposure use the VPC
// application load balancer. A UDP listener needs the gateway engine, because
// no VPC load balancer can send UDP to a LocalNet VM. One load balancer uses
// one engine, so a UDP listener takes every listener into the gateway.
func ChooseEngine(spec v1alpha1.VPCLoadBalancerSpec) (Engine, error) {
	if spec.Exposure == "segment" && spec.Engine == string(EngineVPCALB) {
		return "", errors.New("engine: a VPC load balancer cannot serve exposure segment")
	}
	if IsGateway(spec) {
		return EngineGateway, nil
	}
	for i, l := range spec.Listeners {
		if l.Protocol == "udp" {
			return "", fmt.Errorf("listeners[%d]: UDP needs the gateway engine (a VPC load balancer cannot send UDP to LocalNet VMs)", i)
		}
	}
	return EngineVPCALB, nil
}
