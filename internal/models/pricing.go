package models

import "strings"

// IsFree reports whether the model is known to be free. The explicit Free
// field is the primary three-state result produced from credits (true/false,
// nil = unknown); when only a multiplier is present, zero is authoritative.
// Unknown state is never treated as free.
func (m Model) IsFree() bool {
	if m.Free != nil {
		return *m.Free
	}
	return m.CreditMultiplier != nil && *m.CreditMultiplier == 0
}

// FreeModelIDs returns the public catalog model IDs of known-free models in
// list order (canonical lists expose zero-cost models as <base>-free). Models
// with unknown pricing and paid models are omitted. The result is always
// non-nil so JSON callers encode an empty array rather than null.
func FreeModelIDs(list []Model) []string {
	out := make([]string, 0)
	for _, m := range list {
		if !m.IsFree() {
			continue
		}
		id := strings.TrimSpace(m.ModelID)
		if id == "" {
			id = strings.TrimSpace(m.ID)
		}
		if id == "" {
			continue
		}
		out = append(out, id)
	}
	return out
}
