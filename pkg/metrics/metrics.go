package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/metrics"
)

var (
	// SiteState is 1 while the site's applied state is Active, 0 while Standby.
	SiteState = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{Name: "site_state", Help: "1 when the site is Active, 0 when Standby"},
		[]string{"site"},
	)

	// SiteActivationSeconds is how long each activation took, from the deny on
	// the other site's connection to the last opening on this site.
	SiteActivationSeconds = prometheus.NewHistogram(
		prometheus.HistogramOpts{
			Name:    "site_activation_seconds",
			Help:    "Seconds from the deny on the other site to the last opening on this site",
			Buckets: []float64{30, 60, 90, 120, 150, 180, 240, 300, 600, 900},
		},
	)

	// SiteLinkHealthy is 1 when both connections of the site link are attached.
	SiteLinkHealthy = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{Name: "site_link_healthy", Help: "1 when both connections of the site link are attached"},
		[]string{"site"},
	)

	// VPCAPICallsTotal counts VPC API calls by method and status.
	VPCAPICallsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "vpc_api_calls_total",
			Help: "Total number of VPC API calls",
		},
		[]string{"method", "status"},
	)

	// VPCAPILatency tracks VPC API call latency in seconds.
	VPCAPILatency = prometheus.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "vpc_api_latency_seconds",
			Help:    "Latency of VPC API calls in seconds",
			Buckets: prometheus.ExponentialBuckets(0.1, 2, 10), // 0.1s to ~51s
		},
		[]string{"method"},
	)

	// ReconcileOpsTotal counts reconcile operations by controller and result.
	ReconcileOpsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "reconcile_operations_total",
			Help: "Total reconcile operations by controller and result",
		},
		[]string{"controller", "operation", "result"},
	)

	// OrphanGCDeletionsTotal counts orphan GC deletions by resource type.
	OrphanGCDeletionsTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "orphan_gc_deletions_total",
			Help: "Total orphan GC deletions by resource type",
		},
		[]string{"resource_type"},
	)

	// HAFailoverTotal counts gateway role changes by reason (PodGone, NodeLost,
	// ProbeFailed, Manual, Failback).
	HAFailoverTotal = prometheus.NewCounterVec(
		prometheus.CounterOpts{
			Name: "vng_ha_failover_total",
			Help: "Gateway high availability role changes by reason",
		},
		[]string{"reason"},
	)

	// HAFailoverSeconds is how long a role change took, from the first missed
	// probe (or the request) until the floating IP and routes followed.
	HAFailoverSeconds = prometheus.NewHistogram(
		prometheus.HistogramOpts{
			Name:    "vng_ha_failover_seconds",
			Help:    "Seconds from the first missed probe to the VPC half finished",
			Buckets: []float64{1, 2, 5, 10, 15, 20, 30, 45, 60, 120},
		},
	)

	// HAStandbyReady is 1 while a gateway's standby member answers its probe.
	HAStandbyReady = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "vng_ha_standby_ready",
			Help: "1 when the gateway's standby member is ready, else 0",
		},
		[]string{"namespace", "gateway"},
	)

	// SiteVPNConnectionUp is 1 while a site VPN connection is up, else 0.
	SiteVPNConnectionUp = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "vsv_connection_up",
			Help: "1 when the site VPN connection is up, else 0",
		},
		[]string{"namespace", "name", "connection"},
	)

	// ManagedResourcesGauge tracks the count of managed VPC resources.
	ManagedResourcesGauge = prometheus.NewGaugeVec(
		prometheus.GaugeOpts{
			Name: "managed_resources",
			Help: "Current count of managed VPC resources",
		},
		[]string{"resource_type"},
	)
)

func init() {
	metrics.Registry.MustRegister(
		VPCAPICallsTotal,
		VPCAPILatency,
		ReconcileOpsTotal,
		OrphanGCDeletionsTotal,
		ManagedResourcesGauge,
		HAFailoverTotal,
		HAFailoverSeconds,
		HAStandbyReady,
		SiteVPNConnectionUp,
		SiteState,
		SiteActivationSeconds,
		SiteLinkHealthy,
	)
}
