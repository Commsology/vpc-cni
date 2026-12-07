package vpc

import (
	"context"
	"errors"
	"fmt"
)

// NameConflictError reports that a resource with the expected name exists but
// does not look like the one the operator created for this owner. Callers must
// not adopt it and must not create over it: the name is taken by something
// else.
type NameConflictError struct {
	Name   string
	Reason string
}

func (e *NameConflictError) Error() string {
	return fmt.Sprintf("name conflict: %s is held by a resource that is not ours (%s)", e.Name, e.Reason)
}

// IsNameConflict reports whether err is, or wraps, a NameConflictError.
func IsNameConflict(err error) bool {
	var nc *NameConflictError
	return errors.As(err, &nc)
}

// FindFloatingIPByName returns the floating IP with exactly this name, or nil
// when none exists. A floating IP bound to a target other than wantTargetID is
// a name conflict; an unbound one is accepted, since a create can be
// interrupted before it binds. A list failure is returned as an error so
// callers never treat "could not look" as "not there" and create a duplicate.
func FindFloatingIPByName(ctx context.Context, c Client, name, wantTargetID string) (*FloatingIP, error) {
	fips, err := c.ListFloatingIPs(ctx)
	if err != nil {
		return nil, err
	}
	for i := range fips {
		if fips[i].Name != name {
			continue
		}
		if fips[i].Target != "" && fips[i].Target != wantTargetID {
			return nil, &NameConflictError{Name: name, Reason: fmt.Sprintf("it is bound to %s, not %s", fips[i].Target, wantTargetID)}
		}
		return &fips[i], nil
	}
	return nil, nil
}

// FindVLANAttachmentByName returns the attachment on this bare metal server
// with exactly this name, or nil when none exists. An attachment on a VLAN
// other than wantVLANID is a name conflict. A list failure is returned as an
// error for the same reason as FindFloatingIPByName.
func FindVLANAttachmentByName(ctx context.Context, c Client, bmServerID, name string, wantVLANID int64) (*VLANAttachment, error) {
	atts, err := c.ListVLANAttachments(ctx, bmServerID)
	if err != nil {
		return nil, err
	}
	for i := range atts {
		if atts[i].Name != name {
			continue
		}
		if atts[i].VLANID != wantVLANID {
			return nil, &NameConflictError{Name: name, Reason: fmt.Sprintf("it is on VLAN %d, not %d", atts[i].VLANID, wantVLANID)}
		}
		return &atts[i], nil
	}
	return nil, nil
}

// CheckVNIAdoptable returns a NameConflictError unless the VNI sits in the
// subnet the caller would have created it in.
func CheckVNIAdoptable(vni *VNI, name, wantSubnetID string) error {
	if vni.SubnetID != wantSubnetID {
		return &NameConflictError{Name: name, Reason: fmt.Sprintf("it is in subnet %s, not %s", vni.SubnetID, wantSubnetID)}
	}
	return nil
}
