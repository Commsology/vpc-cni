package networkgateway

import v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"

// activeUplink is the uplink IP VPC routes should deliver to. With high
// availability on it is the active member's uplink IP; otherwise it is
// status.uplinkIP. Every feature that adds a route toward the gateway reads it
// here, so a failover moves them all (roadmap shared rule 3).
func activeUplink(gw *v1alpha1.VPCNetworkGateway) string {
	ha := gw.Status.HighAvailability
	if gw.Spec.HighAvailability == nil || ha == nil {
		return gw.Status.UplinkIP
	}
	for _, m := range ha.Members {
		if m.Index == ha.ActiveMember && m.UplinkIP != "" {
			return m.UplinkIP
		}
	}
	return gw.Status.UplinkIP
}

// activeRouteIP is activeUplink for the route VNI: the active member's route VNI
// address, or "" when it is not known yet.
func activeRouteIP(gw *v1alpha1.VPCNetworkGateway) string {
	ha := gw.Status.HighAvailability
	if gw.Spec.HighAvailability == nil || ha == nil {
		return validIP(gw.Status.RouteIP)
	}
	for _, m := range ha.Members {
		if m.Index == ha.ActiveMember {
			return validIP(m.RouteIP)
		}
	}
	return ""
}

func validIP(ip string) string {
	if ip == "0.0.0.0" {
		return ""
	}
	return ip
}

// haEnabled reports whether the gateway asks for an active and a standby pod.
func haEnabled(gw *v1alpha1.VPCNetworkGateway) bool { return gw.Spec.HighAvailability != nil }
