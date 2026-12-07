package main

import "testing"

func TestMetricsOptions_SecureByDefaultNeedsAFilter(t *testing.T) {
	o := metricsOptions(":8080", true)
	if !o.SecureServing {
		t.Error("secure serving is off: metrics would be plain HTTP")
	}
	if o.FilterProvider == nil {
		t.Error("no filter: anyone who can reach the port could read metrics")
	}
	if o.BindAddress != ":8080" {
		t.Errorf("bind address = %q, want :8080", o.BindAddress)
	}
}

func TestMetricsOptions_InsecureHasNeitherTLSNorFilter(t *testing.T) {
	o := metricsOptions(":8080", false)
	if o.SecureServing || o.FilterProvider != nil {
		t.Errorf("insecure options carry TLS or a filter: %+v", o)
	}
}
