package main

import (
	"context"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/flowauth"
)

// caUpdateAttempts is how many times a lost update race is retried.
const caUpdateAttempts = 5

// loadOrCreateCA reads the CA from the named Secret, which the chart creates
// empty. If the Secret holds no certificate or key yet, it makes a CA and
// stores it with an update against the Secret's version, so two collectors
// starting together end up with the same CA: the one that loses the race
// adopts the winner's. A complete Secret is never written. A Secret that is
// complete but unreadable as a CA is an error: replacing it would invalidate
// every certificate already issued.
func loadOrCreateCA(ctx context.Context, secrets corev1client.SecretInterface, name string, now time.Time) (*flowauth.CA, error) {
	for attempt := 0; attempt < caUpdateAttempts; attempt++ {
		s, err := secrets.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("the chart creates the CA Secret; %s is missing", name)
		}
		if err != nil {
			return nil, fmt.Errorf("reading the CA secret %s: %w", name, err)
		}
		if len(s.Data[corev1.TLSCertKey]) > 0 && len(s.Data[corev1.TLSPrivateKeyKey]) > 0 {
			ca, err := flowauth.LoadCA(s.Data[corev1.TLSCertKey], s.Data[corev1.TLSPrivateKeyKey])
			if err != nil {
				return nil, fmt.Errorf("the CA secret %s is not a usable CA: %w", name, err)
			}
			return ca, nil
		}
		ca, err := flowauth.GenerateCA(now)
		if err != nil {
			return nil, err
		}
		keyPEM, err := ca.KeyPEM()
		if err != nil {
			return nil, err
		}
		if s.Data == nil {
			s.Data = map[string][]byte{}
		}
		s.Data[corev1.TLSCertKey], s.Data[corev1.TLSPrivateKeyKey] = ca.CertPEM(), keyPEM
		_, err = secrets.Update(ctx, s, metav1.UpdateOptions{})
		if err == nil {
			return ca, nil
		}
		if !apierrors.IsConflict(err) {
			return nil, fmt.Errorf("storing the CA in secret %s: %w", name, err)
		}
	}
	return nil, fmt.Errorf("storing the CA in secret %s: still conflicting after %d tries", name, caUpdateAttempts)
}
