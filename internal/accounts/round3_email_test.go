package accounts

import "testing"

func TestRound3SpacedIPLiteralPII(t *testing.T) {
	for _, v := range []string{"user@[ 192.168.1.1 ]", "user@[IPv6:2001:db8::1]", "user@[ 2001:db8::1 ]"} {
		if !IsPIIIdentifier(v) {
			t.Fatalf("expected PII for %q", v)
		}
		if MaskPIIIdentifier(v) == v {
			t.Fatalf("expected masked for %q", v)
		}
	}
}
