package models

import "testing"

func TestAuthoritativeCatalog(t *testing.T) {
	cases := []struct {
		source string
		want   bool
	}{
		{"console", true},
		{"v3_config", true},
		{"upstream", false},
		{"site_catalog", false},
		{"no_credentials", false},
		{"", false},
	}
	for _, c := range cases {
		if got := AuthoritativeCatalog(c.source); got != c.want {
			t.Fatalf("%q: got %v want %v", c.source, got, c.want)
		}
	}
}
