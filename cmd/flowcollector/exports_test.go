package main

import (
	"errors"
	"strings"
	"testing"
)

func files(m map[string]string) func(string) ([]byte, error) {
	return func(p string) ([]byte, error) {
		if s, ok := m[p]; ok {
			return []byte(s), nil
		}
		return nil, errors.New("no such file " + p)
	}
}

func TestLoadExportConfig_OffByDefault(t *testing.T) {
	c, err := loadExportConfig(envMap(nil), files(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.sinks()) != 0 || c.FirewallRule {
		t.Errorf("config = %+v, want nothing on", c)
	}
}

func TestLoadExportConfig_Splunk(t *testing.T) {
	env := map[string]string{
		"EXPORT_SPLUNK_URL": "https://splunk.example.com:8088", "EXPORT_SPLUNK_TOKEN_FILE": "/etc/export/splunk/token",
		"EXPORT_SPLUNK_INDEX": "net", "EXPORT_SPLUNK_SOURCETYPE": "rovs:flow",
	}
	c, err := loadExportConfig(envMap(env), files(map[string]string{"/etc/export/splunk/token": "  hec-secret\n"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Splunk == nil || c.Splunk.Token != "hec-secret" || c.Splunk.Index != "net" || c.Splunk.SourceType != "rovs:flow" {
		t.Fatalf("splunk = %+v", c.Splunk)
	}
	if got := c.sinks(); len(got) != 1 || got[0].Name() != "splunk" {
		t.Errorf("sinks = %v", got)
	}
}

func TestLoadExportConfig_SplunkNeedsHTTPSAndAToken(t *testing.T) {
	tok := files(map[string]string{"/t": "hec-secret", "/empty": "\n"})
	for _, tc := range []struct {
		name string
		env  map[string]string
		want string
	}{
		{"http", map[string]string{"EXPORT_SPLUNK_URL": "http://splunk:8088", "EXPORT_SPLUNK_TOKEN_FILE": "/t"}, "https://"},
		{"no token file", map[string]string{"EXPORT_SPLUNK_URL": "https://splunk:8088"}, "EXPORT_SPLUNK_TOKEN_FILE"},
		{"unreadable", map[string]string{"EXPORT_SPLUNK_URL": "https://splunk:8088", "EXPORT_SPLUNK_TOKEN_FILE": "/nope"}, "token"},
		{"empty token", map[string]string{"EXPORT_SPLUNK_URL": "https://splunk:8088", "EXPORT_SPLUNK_TOKEN_FILE": "/empty"}, "empty"},
		{"token without url", map[string]string{"EXPORT_SPLUNK_TOKEN_FILE": "/t"}, "EXPORT_SPLUNK_URL"},
	} {
		_, err := loadExportConfig(envMap(tc.env), tok)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want it to mention %q", tc.name, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), "hec-secret") {
			t.Errorf("%s: the error shows the token: %v", tc.name, err)
		}
	}
}

func TestLoadExportConfig_QRadarAndIPFIX(t *testing.T) {
	env := map[string]string{
		"EXPORT_QRADAR_ADDR": "qradar.example.com:514",
		"EXPORT_IPFIX_ADDR":  "collector.example.com:4739", "EXPORT_IPFIX_PROTOCOL": "udp", "EXPORT_IPFIX_ENTERPRISE": "12345",
		"EXPORT_FIREWALL_RULE": "true",
	}
	c, err := loadExportConfig(envMap(env), files(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.QRadar == nil || c.QRadar.Network != "tcp" || c.QRadar.Addr != "qradar.example.com:514" {
		t.Errorf("qradar = %+v, want tcp by default", c.QRadar)
	}
	if c.IPFIX == nil || c.IPFIX.Network != "udp" || c.IPFIX.Enterprise != 12345 {
		t.Errorf("ipfix = %+v", c.IPFIX)
	}
	if !c.FirewallRule || len(c.sinks()) != 2 {
		t.Errorf("firewallRule = %v sinks = %d", c.FirewallRule, len(c.sinks()))
	}
}

func TestLoadExportConfig_RejectsBadValues(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"qradar protocol":    {"EXPORT_QRADAR_ADDR": "q:514", "EXPORT_QRADAR_PROTOCOL": "sctp"},
		"ipfix protocol":     {"EXPORT_IPFIX_ADDR": "q:4739", "EXPORT_IPFIX_PROTOCOL": "http"},
		"enterprise":         {"EXPORT_IPFIX_ADDR": "q:4739", "EXPORT_IPFIX_ENTERPRISE": "-1"},
		"enterprise zero":    {"EXPORT_IPFIX_ADDR": "q:4739", "EXPORT_IPFIX_ENTERPRISE": "0"},
		"firewall rule flag": {"EXPORT_FIREWALL_RULE": "maybe"},
		"address no port":    {"EXPORT_QRADAR_ADDR": "qradar.example.com"},
		"bad CA":             {"EXPORT_QRADAR_ADDR": "q:6514", "EXPORT_QRADAR_PROTOCOL": "tls", "EXPORT_CA_FILE": "/ca"},
	} {
		if _, err := loadExportConfig(envMap(env), files(map[string]string{"/ca": "not a certificate"})); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}
