package vpc

import (
	"context"
	"errors"
	"testing"
)

func TestHasGeneratedName(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"rovs-abc-fip-x-1234", true},
		{"rovs-abcd-fip-x-1234", false},
		{"my-fip", false},
		{"rovs-", false},
	}
	for _, c := range cases {
		if got := HasGeneratedName(c.name, "abc"); got != c.want {
			t.Errorf("HasGeneratedName(%q) = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestNamePrefix_Format(t *testing.T) {
	if got := NamePrefix("DAK_1"); got != "rovs-dak-1-" {
		t.Errorf("NamePrefix = %q, want rovs-dak-1-", got)
	}
}

func TestHasClusterTag_CaseInsensitive(t *testing.T) {
	if !HasClusterTag([]string{"rovs-cluster:DAKM"}, "dakm") {
		t.Error("want true for case-different tag")
	}
	if !HasClusterTag([]string{" rovs-cluster:dakm "}, "dakm") {
		t.Error("want true for padded tag")
	}
	if HasClusterTag([]string{"rovs-cluster:other"}, "dakm") {
		t.Error("want false for other cluster")
	}
	if HasClusterTag(nil, "dakm") {
		t.Error("want false for nil tags")
	}
}

func TestIsOurs_PrefixSkipsTagRead(t *testing.T) {
	m := NewMockClient()
	m.ListAttachedTagsFn = func(context.Context, string) ([]string, error) {
		t.Fatal("tag read must not happen for a generated name")
		return nil, nil
	}
	ok, err := IsOurs(context.Background(), m, "rovs-abc-x", "crn:1", "abc")
	if err != nil || !ok {
		t.Fatalf("got %v, %v; want true, nil", ok, err)
	}
}

func TestIsOurs_TagDecides(t *testing.T) {
	ctx := context.Background()
	with := func(tags []string, err error) *MockClient {
		m := NewMockClient()
		m.ListAttachedTagsFn = func(context.Context, string) ([]string, error) { return tags, err }
		return m
	}
	if ok, err := IsOurs(ctx, with([]string{"rovs-cluster:abc"}, nil), "console-fip", "crn:1", "abc"); err != nil || !ok {
		t.Errorf("tagged: got %v, %v", ok, err)
	}
	if ok, err := IsOurs(ctx, with([]string{"env:dev"}, nil), "console-fip", "crn:1", "abc"); err != nil || ok {
		t.Errorf("untagged: got %v, %v", ok, err)
	}
	boom := errors.New("boom")
	if ok, err := IsOurs(ctx, with(nil, boom), "console-fip", "crn:1", "abc"); ok || !errors.Is(err, boom) {
		t.Errorf("error: got %v, %v", ok, err)
	}
}

func TestIsOurs_EmptyCRNFailsClosed(t *testing.T) {
	m := NewMockClient()
	m.ListAttachedTagsFn = func(context.Context, string) ([]string, error) {
		t.Fatal("tag read must not happen without a CRN")
		return nil, nil
	}
	ok, err := IsOurs(context.Background(), m, "console-fip", "", "abc")
	if ok || err == nil {
		t.Fatalf("got %v, %v; want false, error", ok, err)
	}
	if ok, err := IsOurs(context.Background(), m, "rovs-abc-x", "", "abc"); err != nil || !ok {
		t.Fatalf("generated name needs no CRN: got %v, %v", ok, err)
	}
}

func TestTenantTag_Format(t *testing.T) {
	if got := TenantTag("Team_A"); got != "rovs-tenant:team_a" {
		t.Errorf("TenantTag = %q, want rovs-tenant:team_a", got)
	}
}

func TestTenantOf_None(t *testing.T) {
	got, err := TenantOf([]string{"rovs-cluster:x", "other"})
	if err != nil || got != "" {
		t.Errorf("TenantOf = %q, %v; want empty and no error", got, err)
	}
}

func TestTenantOf_One(t *testing.T) {
	got, err := TenantOf([]string{"rovs-cluster:x", " Rovs-Tenant:team-a "})
	if err != nil || got != "team-a" {
		t.Errorf("TenantOf = %q, %v; want team-a", got, err)
	}
}

func TestTenantOf_TwoDifferentRefused(t *testing.T) {
	_, err := TenantOf([]string{"rovs-tenant:a", "rovs-tenant:b"})
	if !errors.Is(err, ErrTwoTenantTags) {
		t.Errorf("err = %v, want ErrTwoTenantTags", err)
	}
}

func TestTenantOf_SameTwiceIsOne(t *testing.T) {
	got, err := TenantOf([]string{"rovs-tenant:a", "ROVS-TENANT:a"})
	if err != nil || got != "a" {
		t.Errorf("TenantOf = %q, %v; want a", got, err)
	}
}

func TestWithTenant(t *testing.T) {
	base := []string{TagOperatorManaged}
	if got := WithTenant(base, ""); len(got) != 1 {
		t.Errorf("no tenant must leave the tags unchanged, got %v", got)
	}
	got := WithTenant(base, "team-a")
	if len(got) != 2 || got[1] != "rovs-tenant:team-a" {
		t.Errorf("WithTenant = %v, want the tenant tag appended", got)
	}
	if len(base) != 1 {
		t.Errorf("WithTenant must not change its input, got %v", base)
	}
}
