package main

import (
	"testing"
	"time"
)

func TestScheduledTraceSettings(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	file, every, addr, err := scheduledTraceSettings(env(map[string]string{
		"SCHEDULED_TRACES_FILE": "/etc/traces/traces.json", "SCHEDULED_TRACES_INTERVAL": "10m", "SCHEDULED_TRACES_METRICS_ADDR": ":9090",
	}))
	if err != nil || file != "/etc/traces/traces.json" || every != 10*time.Minute || addr != ":9090" {
		t.Fatalf("got %q %v %q %v", file, every, addr, err)
	}
	for name, m := range map[string]map[string]string{
		"no file":           {"SCHEDULED_TRACES_INTERVAL": "5m"},
		"no interval":       {"SCHEDULED_TRACES_FILE": "/x"},
		"interval too fast": {"SCHEDULED_TRACES_FILE": "/x", "SCHEDULED_TRACES_INTERVAL": "10s"},
		"interval garbage":  {"SCHEDULED_TRACES_FILE": "/x", "SCHEDULED_TRACES_INTERVAL": "soon"},
	} {
		if _, _, _, err := scheduledTraceSettings(env(m)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	_, _, addr, _ = scheduledTraceSettings(env(map[string]string{"SCHEDULED_TRACES_FILE": "/x", "SCHEDULED_TRACES_INTERVAL": "1m"}))
	if addr != ":9090" {
		t.Errorf("default metrics address %q, want :9090", addr)
	}
}
