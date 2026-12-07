package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flow"
)

// exportConfig is the opt-in export of every per-minute row to Splunk, QRadar
// or an IPFIX collector, from the EXPORT_* environment. Secrets come from
// mounted files, never from the environment itself.
type exportConfig struct {
	Splunk *flow.SplunkConfig
	QRadar *flow.SyslogConfig
	IPFIX  *flow.IPFIXConfig
	// FirewallRule adds the firewall rule that decides each row. It needs the
	// collector to read the firewall policies.
	FirewallRule bool
}

func (c exportConfig) sinks() []flow.Sink {
	var out []flow.Sink
	if c.Splunk != nil {
		out = append(out, flow.NewSplunkSink(*c.Splunk))
	}
	if c.QRadar != nil {
		out = append(out, flow.NewLEEFSink(*c.QRadar))
	}
	if c.IPFIX != nil {
		out = append(out, flow.NewIPFIXSink(*c.IPFIX))
	}
	return out
}

func loadExportConfig(getenv func(string) string, readFile func(string) ([]byte, error)) (exportConfig, error) {
	var c exportConfig
	switch v := getenv("EXPORT_FIREWALL_RULE"); v {
	case "", "false":
	case "true":
		c.FirewallRule = true
	default:
		return c, fmt.Errorf("EXPORT_FIREWALL_RULE must be true or false, got %q", v)
	}

	var tlsCfg *tls.Config
	if ca := getenv("EXPORT_CA_FILE"); ca != "" {
		b, err := readFile(ca)
		if err != nil {
			return c, fmt.Errorf("reading the export CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(b) {
			return c, errors.New("the export CA file holds no PEM certificate")
		}
		tlsCfg = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}
	}

	if url, file := getenv("EXPORT_SPLUNK_URL"), getenv("EXPORT_SPLUNK_TOKEN_FILE"); url != "" || file != "" {
		if url == "" {
			return c, errors.New("EXPORT_SPLUNK_TOKEN_FILE is set but EXPORT_SPLUNK_URL is not")
		}
		if !strings.HasPrefix(url, "https://") {
			return c, fmt.Errorf("EXPORT_SPLUNK_URL must start with https:// (the token is sent in a header), got %q", url)
		}
		if file == "" {
			return c, errors.New("EXPORT_SPLUNK_URL is set but EXPORT_SPLUNK_TOKEN_FILE is not")
		}
		b, err := readFile(file)
		if err != nil {
			return c, fmt.Errorf("reading the Splunk token file: %w", err)
		}
		token := strings.TrimSpace(string(b))
		if token == "" {
			return c, errors.New("the Splunk token file is empty")
		}
		sc := &flow.SplunkConfig{
			URL: url, Token: token, Index: getenv("EXPORT_SPLUNK_INDEX"),
			SourceType: getenv("EXPORT_SPLUNK_SOURCETYPE"), Source: "rovs-vpc-cni-lite", Host: getenv("EXPORT_HOST"),
		}
		if tlsCfg != nil {
			sc.HTTP = httpClientWith(tlsCfg)
		}
		c.Splunk = sc
	}

	if addr := getenv("EXPORT_QRADAR_ADDR"); addr != "" {
		network, err := exportNetwork("EXPORT_QRADAR_PROTOCOL", getenv("EXPORT_QRADAR_PROTOCOL"), addr)
		if err != nil {
			return c, err
		}
		c.QRadar = &flow.SyslogConfig{Network: network, Addr: addr, TLS: tlsCfg, Host: getenv("EXPORT_HOST")}
	}

	if addr := getenv("EXPORT_IPFIX_ADDR"); addr != "" {
		network, err := exportNetwork("EXPORT_IPFIX_PROTOCOL", getenv("EXPORT_IPFIX_PROTOCOL"), addr)
		if err != nil {
			return c, err
		}
		ic := &flow.IPFIXConfig{Network: network, Addr: addr, TLS: tlsCfg, Enterprise: flow.DefaultIPFIXEnterprise}
		if s := getenv("EXPORT_IPFIX_ENTERPRISE"); s != "" {
			n, err := strconv.ParseUint(s, 10, 32)
			if err != nil || n == 0 {
				return c, fmt.Errorf("EXPORT_IPFIX_ENTERPRISE must be a private enterprise number above 0, got %q", s)
			}
			ic.Enterprise = uint32(n)
		}
		c.IPFIX = ic
	}
	return c, nil
}

func exportNetwork(name, v, addr string) (string, error) {
	if v == "" {
		v = "tcp"
	}
	switch v {
	case "tcp", "udp", "tls":
	default:
		return "", fmt.Errorf("%s must be tcp, udp or tls, got %q", name, v)
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return "", fmt.Errorf("export address %q must be host:port", addr)
	}
	return v, nil
}

func httpClientWith(cfg *tls.Config) *http.Client {
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg}}
}
