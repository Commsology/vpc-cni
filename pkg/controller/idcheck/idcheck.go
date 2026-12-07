// Package idcheck checks the VPC IDs that the operator's own resources name
// before a reconciler uses them, so a resource cannot point the operator at
// another team's VPC objects.
//
// Every check returns nil when the ID is acceptable, a *RefusedError when it
// is not (including when the VPC says it does not exist), or the read error
// itself, unwrapped, when the answer could not be read. Callers treat the last
// case as transient.
package idcheck

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// WorkerIDLabel is the Node label that carries the IBM worker ID.
const WorkerIDLabel = "ibm-cloud.kubernetes.io/worker-id"

// Checker holds the operator's own VPC, zone, resource group and cluster ID
// and checks named IDs against them.
type Checker struct {
	VPC                                     vpc.Client
	Nodes                                   client.Reader
	VPCID, Zone, ResourceGroupID, ClusterID string
}

// RefusedError says a named ID breaks a rule. Nothing may be changed for it.
// A refusal with no Field is a whole sentence: Error() is the Reason alone.
type RefusedError struct{ Field, Reason string }

func (e *RefusedError) Error() string {
	if e.Field == "" {
		return e.Reason
	}
	return e.Field + ": " + e.Reason
}

// IsRefused reports whether err is, or wraps, a *RefusedError.
func IsRefused(err error) bool {
	var r *RefusedError
	return errors.As(err, &r)
}

// Wrap names the field in a transient check error: "could not check <field>:
// <err>". A refusal or nil is returned unchanged.
func Wrap(field string, err error) error {
	if err == nil || IsRefused(err) {
		return err
	}
	return fmt.Errorf("could not check %s: %w", field, err)
}

func refuse(field, format string, args ...any) error {
	return &RefusedError{Field: field, Reason: fmt.Sprintf(format, args...)}
}

// VPCIs requires id to be the operator's VPC.
func (c *Checker) VPCIs(field, id string) error {
	if id != c.VPCID {
		return refuse(field, "%q is not this cluster's VPC", id)
	}
	return nil
}

// EmptyOrEqual requires got to be empty or equal to want. what names the
// value in the message, for example "resource group".
func (c *Checker) EmptyOrEqual(field, got, want, what string) error {
	if got != "" && got != want {
		return refuse(field, "%q is not this cluster's %s (%q)", got, what, want)
	}
	return nil
}

// SubnetInVPCZone requires the subnet to be in the operator's VPC and zone.
func (c *Checker) SubnetInVPCZone(ctx context.Context, field, id string) error {
	s, err := c.VPC.GetSubnet(ctx, id)
	if err != nil {
		return missingOr(field, "subnet", id, err)
	}
	if s.VPCID != c.VPCID {
		return notInVPC(field, "subnet", id)
	}
	if s.Zone != c.Zone {
		return refuse(field, "subnet %q is in zone %s, not %s", id, s.Zone, c.Zone)
	}
	return nil
}

// SecurityGroupsInVPC requires every security group to be in the operator's
// VPC. The field named in a refusal carries the index: field[i].
func (c *Checker) SecurityGroupsInVPC(ctx context.Context, field string, ids []string) error {
	for i, id := range ids {
		f := fmt.Sprintf("%s[%d]", field, i)
		sg, err := c.VPC.GetSecurityGroup(ctx, id)
		if err != nil {
			return missingOr(f, "security group", id, err)
		}
		if sg.VPCID != c.VPCID {
			return notInVPC(f, "security group", id)
		}
	}
	return nil
}

// ACLInVPC requires the network ACL to be in the operator's VPC.
func (c *Checker) ACLInVPC(ctx context.Context, field, id string) error {
	acl, err := c.VPC.GetNetworkACL(ctx, id)
	if err != nil {
		return missingOr(field, "network ACL", id, err)
	}
	if acl.VPCID != c.VPCID {
		return notInVPC(field, "network ACL", id)
	}
	return nil
}

// VNIInVPC requires the network interface to sit on a subnet in the
// operator's VPC. A VNI does not carry its VPC, so the subnet is read too.
func (c *Checker) VNIInVPC(ctx context.Context, field, id string) error {
	v, err := c.VPC.GetVNI(ctx, id)
	if err != nil {
		return missingOr(field, "network interface", id, err)
	}
	if v.SubnetID == "" {
		return notInVPC(field, "network interface", id)
	}
	s, err := c.VPC.GetSubnet(ctx, v.SubnetID)
	if err != nil {
		if vpc.IsNotFoundError(err) {
			return notInVPC(field, "network interface", id)
		}
		return err
	}
	if s.VPCID != c.VPCID {
		return notInVPC(field, "network interface", id)
	}
	return nil
}

// WorkerInCluster requires id to be a node of this cluster: either a Node's
// name or the value of its worker-ID label.
func (c *Checker) WorkerInCluster(ctx context.Context, field, id string) error {
	var n corev1.Node
	err := c.Nodes.Get(ctx, client.ObjectKey{Name: id}, &n)
	if err == nil {
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	var nodes corev1.NodeList
	if err := c.Nodes.List(ctx, &nodes, client.MatchingLabels{WorkerIDLabel: id}); err != nil {
		return err
	}
	if len(nodes.Items) == 0 {
		return refuse(field, "%q is not a node in this cluster", id)
	}
	return nil
}

func notInVPC(field, kind, id string) error {
	return refuse(field, "%s %q is not in this cluster's VPC", kind, id)
}

// missingOr turns a VPC 404 into a refusal and returns any other error as is.
func missingOr(field, kind, id string, err error) error {
	if vpc.IsNotFoundError(err) {
		return refuse(field, "%s %q does not exist", kind, id)
	}
	return err
}
