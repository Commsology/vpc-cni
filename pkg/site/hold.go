// Package site answers whether this cluster's site is live, for reconcilers
// that hold back what makes a Standby site reachable.
package site

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

// Hold says whether this site holds back its live resources, and how.
type Hold struct {
	Held bool
	// Mode is "Warm" or "PilotLight"; "" when not held.
	Mode string
	// Reason is in plain words, for status.
	Reason string
}

// For returns the hold for the site named siteName. With no site name, or no
// VPCSite of that name, nothing is held: a single-site cluster runs as before.
// A site is live only when its spec and its applied status are both Active, so
// gateways go live after the link swap, and a raised epoch on a site that is
// already Active does not hold them.
func For(ctx context.Context, r client.Reader, siteName string) (Hold, error) {
	if siteName == "" {
		return Hold{}, nil
	}
	var list v1alpha1.VPCSiteList
	if err := r.List(ctx, &list); err != nil {
		return Hold{}, fmt.Errorf("list VPCSites: %w", err)
	}
	if names := Named(list.Items, siteName); len(names) > 1 {
		return Hold{}, DuplicateError(siteName, names)
	}
	for i := range list.Items {
		s := &list.Items[i]
		if s.Spec.Name != siteName {
			continue
		}
		if s.Spec.State == "Active" && s.Status.State == "Active" {
			return Hold{}, nil
		}
		mode := s.Spec.StandbyMode
		if mode == "" {
			mode = "Warm"
		}
		reason := fmt.Sprintf("site %s is Standby (%s)", siteName, mode)
		if s.Spec.State == "Active" {
			reason = fmt.Sprintf("site %s is becoming Active", siteName)
		}
		return Hold{Held: true, Mode: mode, Reason: reason}, nil
	}
	return Hold{}, nil
}

// Named returns the object names of the VPCSites whose spec.name is siteName, sorted.
func Named(sites []v1alpha1.VPCSite, siteName string) []string {
	var names []string
	for i := range sites {
		if sites[i].Spec.Name == siteName {
			names = append(names, sites[i].Name)
		}
	}
	sort.Strings(names)
	return names
}

// DuplicateError says that more than one VPCSite names the site.
func DuplicateError(siteName string, names []string) error {
	return fmt.Errorf("more than one VPCSite names site %s: %s", siteName, strings.Join(names, ", "))
}
