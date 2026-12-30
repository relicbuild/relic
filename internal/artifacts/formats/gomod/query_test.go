package gomod

import (
	"strings"
	"testing"
)

func TestValidQuery(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name, query string
		want        bool
	}{
		{
			"branch",
			"master",
			true,
		},
		{
			"branch with upper-case letters",
			"!feature-!x",
			true,
		},
		{
			"commit",
			"0f11ee6918f4",
			true,
		},
		{
			"tag that is not a full version",
			"v1.2",
			true,
		},
		{
			"version",
			"v1.2.3",
			false,
		},
		{
			"version with upper-case letters",
			"v1.2.3-!r!c1",
			false,
		},
		{
			"upper-case letters that are not encoded",
			"Master",
			false,
		},
		{
			"empty",
			"",
			false,
		},
		{
			"folder",
			"feature/x",
			false,
		},
		{
			"parent folder",
			"..",
			false,
		},
		{
			"range",
			"a..b",
			false,
		},
		{
			"flag",
			"-x",
			false,
		},
		{
			"query string",
			"master?x=1",
			false,
		},
		{
			"space",
			"a b",
			false,
		},
		{
			"line break",
			"master\n",
			false,
		},
		{
			"too long",
			strings.Repeat("a", 256),
			false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := ValidQuery(tt.query); got != tt.want {
				t.Errorf("ValidQuery(%q) = %v, want %v", tt.query, got, tt.want)
			}
		})
	}
}
