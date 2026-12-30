package checkin

import (
	"strings"
	"testing"
)

func TestRedactEgressQueryFragment(t *testing.T) {
	got := redactEgress("http://alice:pw@proxy.example:8080/?token=SECRET#frag")
	if strings.Contains(got, "alice") || strings.Contains(got, "pw") || strings.Contains(got, "SECRET") || strings.Contains(got, "frag") {
		t.Fatalf("redactEgress leaked credentials/query: %q", got)
	}
}
