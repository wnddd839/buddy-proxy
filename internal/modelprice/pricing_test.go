package modelprice_test

import (
	"math"
	"testing"

	"github.com/wnddd839/codebuddy-proxy/internal/modelprice"
)

func TestParseCredits(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want float64
		ok   bool
	}{
		{name: "international suffix credits", raw: "x0.00 credits", want: 0, ok: true},
		{name: "international bare x", raw: "x0.29", want: 0.29, ok: true},
		{name: "x integer zero", raw: "x0", want: 0, ok: true},
		{name: "domestic zero", raw: "0", want: 0, ok: true},
		{name: "domestic decimal zero", raw: "0.00", want: 0, ok: true},
		{name: "domestic integer one", raw: "1", want: 1, ok: true},
		{name: "uppercase and surrounding whitespace", raw: "  X0.29   CREDITS  ", want: 0.29, ok: true},
		{name: "whitespace between x and number", raw: " x  0.29  credits ", want: 0.29, ok: true},
		{name: "singular credit", raw: "x1 credit", want: 1, ok: true},
		{name: "empty", raw: "", ok: false},
		{name: "whitespace only", raw: "   ", ok: false},
		{name: "nil marker", raw: "<nil>", ok: false},
		{name: "scientific underflow must not look free", raw: "1e-400", ok: false},
		{name: "scientific notation rejected", raw: "1e3", ok: false},
		{name: "NaN", raw: "NaN", ok: false},
		{name: "positive infinity", raw: "Inf", ok: false},
		{name: "negative infinity", raw: "-Infinity", ok: false},
		{name: "negative", raw: "-0.29", ok: false},
		{name: "negative zero", raw: "-0", ok: false},
		{name: "trailing extra token", raw: "x0.29 credits extra", ok: false},
		{name: "duplicate credit token", raw: "0.29 credits credits", ok: false},
		{name: "leading junk", raw: "credits 0.29", ok: false},
		{name: "non numeric", raw: "free", ok: false},
		{name: "only x", raw: "x", ok: false},
		{name: "x with credit only", raw: "x credits", ok: false},
		{name: "attached credit suffix without space", raw: "x0.29credits", ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := modelprice.ParseCredits(tt.raw)
			if ok != tt.ok {
				t.Fatalf("ParseCredits(%q) ok=%v want %v (value=%v)", tt.raw, ok, tt.ok, got)
			}
			if !tt.ok {
				if got != 0 {
					t.Fatalf("ParseCredits(%q) on failure value=%v want 0", tt.raw, got)
				}
				return
			}
			if math.IsNaN(got) || math.IsInf(got, 0) {
				t.Fatalf("ParseCredits(%q) returned non-finite %v", tt.raw, got)
			}
			if got != tt.want {
				t.Fatalf("ParseCredits(%q)=%v want %v", tt.raw, got, tt.want)
			}
		})
	}
}

func TestClassify(t *testing.T) {
	tests := []struct {
		name     string
		raw      string
		wantMult float64
		wantFree bool
		wantOK   bool
	}{
		{name: "zero with suffix is free", raw: "x0.00 credits", wantMult: 0, wantFree: true, wantOK: true},
		{name: "plain zero is free", raw: "0", wantMult: 0, wantFree: true, wantOK: true},
		{name: "decimal zero is free", raw: "0.00", wantMult: 0, wantFree: true, wantOK: true},
		{name: "positive multiplier is paid", raw: "x0.29 credits", wantMult: 0.29, wantFree: false, wantOK: true},
		{name: "empty is unknown", raw: "", wantOK: false},
		{name: "unparseable is unknown", raw: "N/A", wantOK: false},
		{name: "negative is unknown", raw: "-0.1", wantOK: false},
		{name: "NaN is unknown", raw: "NaN", wantOK: false},
		{name: "infinity is unknown", raw: "Inf", wantOK: false},
		{name: "trailing token is unknown", raw: "0 credits extra", wantOK: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mult, free, ok := modelprice.Classify(tt.raw)
			if ok != tt.wantOK || free != tt.wantFree || mult != tt.wantMult {
				t.Fatalf("Classify(%q)=(%v,%v,%v) want (%v,%v,%v)", tt.raw, mult, free, ok, tt.wantMult, tt.wantFree, tt.wantOK)
			}
		})
	}
}
