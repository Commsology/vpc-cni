package network

import "testing"

func TestOperatorNamespaceFromEnv(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "custom-ns")
	if got := OperatorNamespace(); got != "custom-ns" {
		t.Errorf("OperatorNamespace() = %q, want custom-ns", got)
	}
	t.Setenv("POD_NAMESPACE", "")
	if got := OperatorNamespace(); got != "rovs-vpc-cni-lite" {
		t.Errorf("OperatorNamespace() default = %q, want rovs-vpc-cni-lite", got)
	}
}
