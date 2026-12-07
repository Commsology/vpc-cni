package vpc

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/IBM/platform-services-go-sdk/globaltaggingv1"
)

// TagService reads and writes user tags on a resource, by CRN.
type TagService interface {
	ListAttachedTags(ctx context.Context, crn string) ([]string, error)
	AttachTags(ctx context.Context, crn string, tags []string) error
	DetachTenantTag(ctx context.Context, crn, tenant string) error
}

var (
	errNoTagger = errors.New("tagging is not configured")
	errNoCRN    = errors.New("resource has no CRN")
)

const tagPageLimit int64 = 1000

// ListAttachedTags returns every user tag attached to the resource with crn.
func (c *vpcClient) ListAttachedTags(ctx context.Context, crn string) ([]string, error) {
	if c.tagger == nil {
		return nil, errNoTagger
	}
	if crn == "" {
		return nil, errNoCRN
	}
	var tags []string
	for offset := int64(0); ; offset += tagPageLimit {
		opts := c.tagger.NewListTagsOptions().
			SetAttachedTo(crn).
			SetTagType("user").
			SetLimit(tagPageLimit).
			SetOffset(offset)
		list, _, err := c.tagger.ListTagsWithContext(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("listing tags for %s: %w", crn, err)
		}
		for _, item := range list.Items {
			tags = append(tags, derefString(item.Name))
		}
		if int64(len(list.Items)) < tagPageLimit {
			return tags, nil
		}
	}
}

// AttachTags attaches user tags to the resource with crn and returns any failure.
func (c *vpcClient) AttachTags(ctx context.Context, crn string, tags []string) error {
	if c.tagger == nil {
		return errNoTagger
	}
	if crn == "" {
		return errNoCRN
	}
	tagType := "user"
	_, _, err := c.tagger.AttachTagWithContext(ctx, &globaltaggingv1.AttachTagOptions{
		Resources: []globaltaggingv1.Resource{{ResourceID: &crn}},
		TagNames:  tags,
		TagType:   &tagType,
	})
	if err != nil {
		return fmt.Errorf("tagging %s: %w", crn, err)
	}
	return nil
}

// DetachTenantTag removes the tag that names tenant from the resource with crn.
// It removes nothing else, and does nothing when the tag is not there.
func (c *vpcClient) DetachTenantTag(ctx context.Context, crn, tenant string) error {
	tags, err := c.ListAttachedTags(ctx, crn)
	if err != nil {
		return err
	}
	want := strings.ToLower(TenantTag(tenant))
	var found []string
	for _, t := range tags {
		if strings.ToLower(strings.TrimSpace(t)) == want {
			found = append(found, t)
		}
	}
	if len(found) == 0 {
		return nil
	}
	tagType := "user"
	_, _, err = c.tagger.DetachTagWithContext(ctx, &globaltaggingv1.DetachTagOptions{
		Resources: []globaltaggingv1.Resource{{ResourceID: &crn}},
		TagNames:  found,
		TagType:   &tagType,
	})
	if err != nil {
		return fmt.Errorf("removing tenant tag from %s: %w", crn, err)
	}
	return nil
}
