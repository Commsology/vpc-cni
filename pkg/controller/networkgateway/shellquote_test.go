package networkgateway

import "testing"

func TestShq(t *testing.T) {
	cases := map[string]string{
		"a'b":      `'a'\''b'`,
		"":         `''`,
		"plain":    `'plain'`,
		"a b;$(x)": `'a b;$(x)'`,
		"'":        `''\'''`,
	}
	for in, want := range cases {
		if got := shq(in); got != want {
			t.Errorf("shq(%q) = %s, want %s", in, got, want)
		}
	}
}
