package provider

import (
	"fmt"
	"testing"
)

func TestAccumulatorSnapshotSortsToolCallFragmentsByIndex(t *testing.T) {
	for attempt := 0; attempt < 20; attempt++ {
		a := newAccumulator()
		for _, index := range []int{5, 0, 3, 1, 4, 2} {
			a.push(Event{
				Type:           "tool_call_delta",
				Index:          index,
				ID:             fmt.Sprintf("call_%d", index),
				Name:           fmt.Sprintf("tool_%d", index),
				ArgumentsDelta: fmt.Sprintf(`{"i":%d}`, index),
			})
		}
		turn := a.snapshot(nil)
		if len(turn.ToolUses) != 6 {
			t.Fatalf("attempt %d: toolUses=%d want 6", attempt, len(turn.ToolUses))
		}
		for i, tool := range turn.ToolUses {
			wantName := fmt.Sprintf("tool_%d", i)
			wantID := fmt.Sprintf("call_%d", i)
			if tool.Name != wantName || tool.ID != wantID {
				t.Fatalf("attempt %d: tool[%d]=(%q,%q), want (%q,%q); all=%+v", attempt, i, tool.Name, tool.ID, wantName, wantID, turn.ToolUses)
			}
		}
	}
}
