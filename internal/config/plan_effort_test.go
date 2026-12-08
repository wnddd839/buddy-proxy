package config

import "testing"

func TestNormalizePlanFirstEffort(t *testing.T) {
	cases := map[string]string{
		"":        "low",
		"minimal": "low",
		"low":     "low",
		"medium":  "high",
		"high":    "high",
		"xhigh":   "high",
		"max":     "max",
		"ultra":   "max",
		"bogus":   "low",
	}
	for in, want := range cases {
		if got := NormalizePlanFirstEffort(in); got != want {
			t.Fatalf("%q: got %q want %q", in, got, want)
		}
	}
}
