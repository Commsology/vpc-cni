package main

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	ktesting "k8s.io/client-go/testing"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flowauth"
)

var secretGR = schema.GroupResource{Resource: "secrets"}

func emptyCASecret() *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "flow", Name: "flow-ca", ResourceVersion: "1"},
		Type:       corev1.SecretTypeOpaque,
	}
}

func countActions(kube *fake.Clientset, verb string) int {
	n := 0
	for _, a := range kube.Actions() {
		if a.GetVerb() == verb && a.GetResource().Resource == "secrets" {
			n++
		}
	}
	return n
}

func TestLoadOrCreateCA_MissingSecretIsAnError(t *testing.T) {
	kube := fake.NewSimpleClientset()
	_, err := loadOrCreateCA(context.Background(), kube.CoreV1().Secrets("flow"), "flow-ca", time.Now())
	if err == nil {
		t.Fatal("want an error: the chart creates the Secret")
	}
	if n := countActions(kube, "create"); n != 0 {
		t.Errorf("create calls = %d, want none", n)
	}
}

func TestLoadOrCreateCA_FillsEmptySecretThenReuses(t *testing.T) {
	kube := fake.NewSimpleClientset(emptyCASecret())
	ctx := context.Background()
	ca1, err := loadOrCreateCA(ctx, kube.CoreV1().Secrets("flow"), "flow-ca", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s, _ := kube.CoreV1().Secrets("flow").Get(ctx, "flow-ca", metav1.GetOptions{})
	if len(s.Data["tls.crt"]) == 0 || len(s.Data["tls.key"]) == 0 {
		t.Fatalf("secret keys = %v", s.Data)
	}
	if n := countActions(kube, "create"); n != 0 {
		t.Errorf("create calls = %d, want none", n)
	}
	updates := countActions(kube, "update")
	ca2, err := loadOrCreateCA(ctx, kube.CoreV1().Secrets("flow"), "flow-ca", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if string(ca1.CertPEM()) != string(ca2.CertPEM()) {
		t.Error("second start made a new CA instead of loading the stored one")
	}
	if n := countActions(kube, "update"); n != updates {
		t.Error("a complete Secret was written again")
	}
}

func TestLoadOrCreateCA_CompleteSecretIsNeverOverwritten(t *testing.T) {
	existing, _ := flowauth.GenerateCA(time.Now())
	key, _ := existing.KeyPEM()
	s := emptyCASecret()
	s.Data = map[string][]byte{"tls.crt": existing.CertPEM(), "tls.key": key}
	kube := fake.NewSimpleClientset(s)
	got, err := loadOrCreateCA(context.Background(), kube.CoreV1().Secrets("flow"), "flow-ca", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if string(got.CertPEM()) != string(existing.CertPEM()) {
		t.Error("did not load the stored CA")
	}
	if countActions(kube, "update")+countActions(kube, "create") != 0 {
		t.Error("a complete Secret was written")
	}
}

// Two collectors start together: this one loses the update race and must
// adopt the CA the winner stored.
func TestLoadOrCreateCA_ConflictAdoptsWinnersCA(t *testing.T) {
	kube := fake.NewSimpleClientset(emptyCASecret())
	winner, _ := flowauth.GenerateCA(time.Now())
	key, _ := winner.KeyPEM()
	first := true
	kube.PrependReactor("update", "secrets", func(ktesting.Action) (bool, runtime.Object, error) {
		if !first {
			return false, nil, nil
		}
		first = false
		w := emptyCASecret()
		w.ResourceVersion = "2"
		w.Data = map[string][]byte{"tls.crt": winner.CertPEM(), "tls.key": key}
		_ = kube.Tracker().Update(corev1GVR(), w, "flow")
		return true, nil, apierrors.NewConflict(secretGR, "flow-ca", nil)
	})
	got, err := loadOrCreateCA(context.Background(), kube.CoreV1().Secrets("flow"), "flow-ca", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if string(got.CertPEM()) != string(winner.CertPEM()) {
		t.Error("did not adopt the CA the other collector stored")
	}
}

func TestLoadOrCreateCA_ConflictWithStillEmptySecretRetries(t *testing.T) {
	kube := fake.NewSimpleClientset(emptyCASecret())
	conflicts := 2
	kube.PrependReactor("update", "secrets", func(ktesting.Action) (bool, runtime.Object, error) {
		if conflicts > 0 {
			conflicts--
			return true, nil, apierrors.NewConflict(secretGR, "flow-ca", nil)
		}
		return false, nil, nil
	})
	if _, err := loadOrCreateCA(context.Background(), kube.CoreV1().Secrets("flow"), "flow-ca", time.Now()); err != nil {
		t.Fatal(err)
	}
}

func TestLoadOrCreateCA_GivesUpAfterRepeatedConflicts(t *testing.T) {
	kube := fake.NewSimpleClientset(emptyCASecret())
	kube.PrependReactor("update", "secrets", func(ktesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewConflict(secretGR, "flow-ca", nil)
	})
	if _, err := loadOrCreateCA(context.Background(), kube.CoreV1().Secrets("flow"), "flow-ca", time.Now()); err == nil {
		t.Fatal("want an error after repeated conflicts")
	}
}

func TestLoadOrCreateCA_CorruptSecretIsAnError(t *testing.T) {
	s := emptyCASecret()
	s.Data = map[string][]byte{"tls.crt": []byte("x"), "tls.key": []byte("y")}
	kube := fake.NewSimpleClientset(s)
	if _, err := loadOrCreateCA(context.Background(), kube.CoreV1().Secrets("flow"), "flow-ca", time.Now()); err == nil {
		t.Fatal("want an error, not a silently replaced CA")
	}
	if countActions(kube, "update") != 0 {
		t.Error("a corrupt Secret was overwritten")
	}
}

func corev1GVR() schema.GroupVersionResource {
	return schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
}
