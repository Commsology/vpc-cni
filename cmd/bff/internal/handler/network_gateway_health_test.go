package handler

import (
	"strings"
	"testing"
)

func TestGatewayHealth_OkWhenQuiet(t *testing.T) {
	status, reasons := gatewayHealth(12, []InterfaceSummary{{Name: "net1"}})
	if status != "ok" || len(reasons) != 0 {
		t.Fatalf("got %s %v, want ok with no reasons", status, reasons)
	}
}

func TestGatewayHealth_WarnsWhenConntrackIsFilling(t *testing.T) {
	status, reasons := gatewayHealth(85, nil)
	if status != "warning" || len(reasons) != 1 || !strings.Contains(reasons[0], "85%") {
		t.Fatalf("got %s %v, want a warning naming 85%%", status, reasons)
	}
}

func TestGatewayHealth_CriticalWhenConntrackIsFull(t *testing.T) {
	status, _ := gatewayHealth(97, nil)
	if status != "critical" {
		t.Fatalf("got %s, want critical at 97%%", status)
	}
}

func TestGatewayHealth_WarnsOnInterfaceErrors(t *testing.T) {
	status, reasons := gatewayHealth(1, []InterfaceSummary{{Name: "net1", RxErrs: 0.5}, {Name: "net2"}})
	if status != "warning" || len(reasons) != 1 || !strings.Contains(reasons[0], "net1") {
		t.Fatalf("got %s %v, want a warning naming net1", status, reasons)
	}
}

func TestGatewayHealth_TheWorstReasonSetsTheStatus(t *testing.T) {
	status, reasons := gatewayHealth(96, []InterfaceSummary{{Name: "net1", TxErrs: 2}})
	if status != "critical" || len(reasons) != 2 {
		t.Fatalf("got %s %v, want critical with two reasons", status, reasons)
	}
}
