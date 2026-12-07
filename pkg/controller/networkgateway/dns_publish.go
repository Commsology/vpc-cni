package networkgateway

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/dnssvcs"
)

// dnsOwnerPrefix starts the name of the TXT record that marks an address as
// made by this operator: _vpc-cni-owner.<host> holds the owner tag. DNS
// Services records carry no tags or comments, so ownership is a record.
const dnsOwnerPrefix = "_vpc-cni-owner."

const publishTTL = 60

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// publishedNames picks the names to publish: one address per name, from the
// first network (by interface name) that carries it. A name that is not a
// single DNS label cannot be published and is left out.
func publishedNames(bindings map[string][]binding) map[string]string {
	ifs := make([]string, 0, len(bindings))
	for ifName := range bindings {
		ifs = append(ifs, ifName)
	}
	sort.Strings(ifs)
	out := map[string]string{}
	for _, ifName := range ifs {
		for _, b := range bindings[ifName] {
			if b.Hostname == "" || b.IP == "" || !dnsLabel.MatchString(b.Hostname) {
				continue
			}
			if _, seen := out[b.Hostname]; !seen {
				out[b.Hostname] = b.IP
			}
		}
	}
	return out
}

func dnsOwnerTag(clusterID string, vng *v1alpha1.VPCNetworkGateway) string {
	return "vpc-cni-lite:" + clusterID + ":" + vng.Namespace + "/" + vng.Name
}

func firstLabel(name string) string {
	label, _, _ := strings.Cut(name, ".")
	return label
}

type publishResult struct {
	// Conflicts are names left alone because a record the operator did not make
	// already holds them.
	Conflicts []string
}

// syncVMNames makes the zone hold exactly want (name to address) among the
// records this owner made. It writes the owner record before the address and
// removes the address before the owner record, so a failure part way never
// leaves an address that the operator would later refuse to remove.
func syncVMNames(ctx context.Context, c dnssvcs.Client, instanceID, zoneID, owner string, want map[string]string) (publishResult, error) {
	var res publishResult
	txts, err := c.ListRecords(ctx, instanceID, zoneID, "TXT")
	if err != nil {
		return res, err
	}
	as, err := c.ListRecords(ctx, instanceID, zoneID, "A")
	if err != nil {
		return res, err
	}
	ours := map[string]dnssvcs.Record{} // label -> owner record
	for _, t := range txts {
		if rest, ok := strings.CutPrefix(t.Name, dnsOwnerPrefix); ok && t.Content == owner {
			ours[firstLabel(rest)] = t
		}
	}
	addrs := map[string][]dnssvcs.Record{} // label -> A records
	for _, a := range as {
		l := firstLabel(a.Name)
		addrs[l] = append(addrs[l], a)
	}

	names := make([]string, 0, len(want))
	for n := range want {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		ip := want[name]
		_, isOurs := ours[name]
		cur := addrs[name]
		if !isOurs && len(cur) > 0 {
			res.Conflicts = append(res.Conflicts, name)
			continue
		}
		if !isOurs {
			if _, err := c.CreateRecord(ctx, instanceID, zoneID, dnssvcs.Record{Name: dnsOwnerPrefix + name, Type: "TXT", Content: owner, TTL: publishTTL}); err != nil {
				return res, fmt.Errorf("publish %s: %w", name, err)
			}
		}
		switch {
		case len(cur) == 0:
			if _, err := c.CreateRecord(ctx, instanceID, zoneID, dnssvcs.Record{Name: name, Type: "A", Content: ip, TTL: publishTTL}); err != nil {
				return res, fmt.Errorf("publish %s: %w", name, err)
			}
		case len(cur) == 1 && cur[0].Content == ip:
		default:
			// Our record, wrong address (or extra addresses): keep one, set it, drop the rest.
			if cur[0].Content != ip || cur[0].TTL != publishTTL {
				if _, err := c.UpdateRecord(ctx, instanceID, zoneID, dnssvcs.Record{ID: cur[0].ID, Name: name, Type: "A", Content: ip, TTL: publishTTL}); err != nil {
					return res, fmt.Errorf("publish %s: %w", name, err)
				}
			}
			for _, extra := range cur[1:] {
				if err := c.DeleteRecord(ctx, instanceID, zoneID, extra.ID); err != nil {
					return res, fmt.Errorf("publish %s: %w", name, err)
				}
			}
		}
	}

	gone := make([]string, 0)
	for label := range ours {
		if _, keep := want[label]; !keep {
			gone = append(gone, label)
		}
	}
	sort.Strings(gone)
	for _, label := range gone {
		for _, a := range addrs[label] {
			if err := c.DeleteRecord(ctx, instanceID, zoneID, a.ID); err != nil {
				return res, fmt.Errorf("remove %s: %w", label, err)
			}
		}
		if err := c.DeleteRecord(ctx, instanceID, zoneID, ours[label].ID); err != nil {
			return res, fmt.Errorf("remove %s: %w", label, err)
		}
	}
	return res, nil
}

// publishDNS keeps the DNS Services zone in step with spec.dns.publish and the
// names of bound VMs. It never stops the gateway: a failure becomes the
// DNSPublished condition, and the returned error asks for a sooner retry.
func (r *Reconciler) publishDNS(ctx context.Context, vng *v1alpha1.VPCNetworkGateway, names map[string]string) error {
	var want *v1alpha1.DNSPublish
	if vng.Spec.DNS != nil {
		want = vng.Spec.DNS.Publish
	}
	owner := dnsOwnerTag(r.ClusterID, vng)

	if prev := vng.Status.PublishedDNS; prev != nil && (want == nil || *prev != *want) {
		if r.DNSPublisher == nil {
			return r.dnsCondition(vng, fmt.Errorf("no DNS Services client; records in zone %s were not removed", prev.ZoneID))
		}
		if _, err := syncVMNames(ctx, r.DNSPublisher, prev.InstanceID, prev.ZoneID, owner, nil); err != nil {
			return r.dnsCondition(vng, fmt.Errorf("remove names from zone %s: %w", prev.ZoneID, err))
		}
		vng.Status.PublishedDNS = nil
	}
	if want == nil {
		meta.RemoveStatusCondition(&vng.Status.Conditions, "DNSPublished")
		return nil
	}
	if !slices.Contains(r.DNSPublishAllow, want.InstanceID+"/"+want.ZoneID) {
		// The admin took the zone off the list: what this gateway wrote there
		// earlier goes too. Only its own records are removed; a failure keeps
		// the status so the removal is retried.
		if prev := vng.Status.PublishedDNS; prev != nil {
			if r.DNSPublisher == nil {
				return r.dnsCondition(vng, fmt.Errorf("no DNS Services client; records in zone %s were not removed", prev.ZoneID))
			}
			if _, err := syncVMNames(ctx, r.DNSPublisher, prev.InstanceID, prev.ZoneID, owner, nil); err != nil {
				return r.dnsCondition(vng, fmt.Errorf("remove names from zone %s: %w", prev.ZoneID, err))
			}
			vng.Status.PublishedDNS = nil
		}
		return r.dnsForbidden(vng, fmt.Errorf("zone %s of instance %s is not on the operator's DNS publish allowlist (chart value dnsPublish.allow)", want.ZoneID, want.InstanceID))
	}
	if r.DNSPublisher == nil {
		return r.dnsCondition(vng, fmt.Errorf("the operator has no DNS Services client"))
	}
	vng.Status.PublishedDNS = want.DeepCopy() // before the first write, so a half-done pass is still cleaned up
	res, err := syncVMNames(ctx, r.DNSPublisher, want.InstanceID, want.ZoneID, owner, names)
	if err != nil {
		return r.dnsCondition(vng, err)
	}
	cond := metav1.Condition{Type: "DNSPublished", Status: metav1.ConditionTrue, Reason: "Published", ObservedGeneration: vng.Generation,
		Message: fmt.Sprintf("%d VM name(s) published to zone %s", len(names)-len(res.Conflicts), want.ZoneID)}
	if len(res.Conflicts) > 0 {
		cond.Reason = "NameTaken"
		cond.Message += "; not published because a record the operator did not make holds the name: " + strings.Join(res.Conflicts, ", ")
	}
	meta.SetStatusCondition(&vng.Status.Conditions, cond)
	return nil
}

func (r *Reconciler) dnsCondition(vng *v1alpha1.VPCNetworkGateway, err error) error {
	return r.dnsFailure(vng, "PublishFailed", err)
}

// dnsForbidden reports a zone the cluster admin did not allow. No call is made.
func (r *Reconciler) dnsForbidden(vng *v1alpha1.VPCNetworkGateway, err error) error {
	return r.dnsFailure(vng, "Forbidden", err)
}

func (r *Reconciler) dnsFailure(vng *v1alpha1.VPCNetworkGateway, reason string, err error) error {
	meta.SetStatusCondition(&vng.Status.Conditions, metav1.Condition{
		Type: "DNSPublished", Status: metav1.ConditionFalse, Reason: reason,
		Message: err.Error(), ObservedGeneration: vng.Generation,
	})
	return err
}
