package models

import "testing"

func findModel(list []Model, id string) (Model, bool) {
	for _, m := range list {
		if m.ID == id {
			return m, true
		}
	}
	return Model{}, false
}

func TestCanonicalizeModelsCollapsesVariantSuffixesAndLabelsFree(t *testing.T) {
	zero := 0.0
	paid := 0.1
	free := true
	notFree := false
	raw := []Model{
		{ID: "hy4flash", ModelID: "hy4flash", UpstreamID: "hy4flash", CreditMultiplier: &paid, Free: &notFree},
		{ID: "hy4flash-free", ModelID: "hy4flash-free", UpstreamID: "hy4flash-free", CreditMultiplier: &zero, Free: &free},
		{ID: "hy4.1-flash", ModelID: "hy4.1-flash", UpstreamID: "hy4.1-flash", CreditMultiplier: &zero, Free: &free},
		{ID: "hy4.1-flash-paid", ModelID: "hy4.1-flash-paid", UpstreamID: "hy4.1-flash-paid", CreditMultiplier: &paid, Free: &notFree},
		{ID: "deepseek-v4.1-flash-sg", ModelID: "deepseek-v4.1-flash-sg", UpstreamID: "deepseek-v4.1-flash-sg", CreditMultiplier: &paid, Free: &notFree},
		{ID: "deepseek-v4.1-flash", ModelID: "deepseek-v4.1-flash", UpstreamID: "deepseek-v4.1-flash", CreditMultiplier: &zero, Free: &free},
		{ID: "kimi-k3.2-flash", ModelID: "kimi-k3.2-flash", UpstreamID: "kimi-k3.2-flash", CreditMultiplier: &paid, Free: &notFree},
		{ID: "kimi-k3.2-flash-paid", ModelID: "kimi-k3.2-flash-paid", UpstreamID: "kimi-k3.2-flash-paid", CreditMultiplier: &paid, Free: &notFree},
		{ID: "quick-answer", ModelID: "quick-answer", UpstreamID: "quick-answer", CreditMultiplier: &zero, Free: &free},
		{ID: "auto", ModelID: "auto", UpstreamID: "auto"},
		{ID: "hy4-flash-free", ModelID: "hy4-flash-free", UpstreamID: "hy4-flash-free", CreditMultiplier: &paid, Free: &notFree},
	}
	got := CanonicalizeModels(raw)
	ids := make([]string, 0, len(got))
	for _, m := range got {
		ids = append(ids, m.ID)
		if m.ID != m.ModelID {
			t.Fatalf("public ID and ModelID must match: %+v", m)
		}
	}
	for _, id := range ids {
		if len(id) >= 5 && id[len(id)-5:] == "-paid" {
			t.Fatalf("canonical list must not expose -paid: %v", ids)
		}
		if len(id) >= 3 && id[len(id)-3:] == "-sg" {
			t.Fatalf("canonical list must not expose -sg: %v", ids)
		}
	}
	for _, want := range []string{
		"hy4flash", "hy4flash-free",
		"hy4.1-flash", "hy4.1-flash-free",
		"deepseek-v4.1-flash", "deepseek-v4.1-flash-free",
		"kimi-k3.2-flash", "quick-answer-free", "auto", "hy4-flash",
	} {
		if _, ok := findModel(got, want); !ok {
			t.Fatalf("missing canonical model %q in %v", want, ids)
		}
	}
	if _, ok := findModel(got, "kimi-k3.2-flash-paid"); ok {
		t.Fatal("duplicate -paid variant must be dropped")
	}
	if _, ok := findModel(got, "quick-answer"); ok {
		t.Fatal("free-only model must be exposed only as -free")
	}
	if m, _ := findModel(got, "hy4.1-flash-free"); m.UpstreamID != "hy4.1-flash" || m.Free == nil || !*m.Free {
		t.Fatalf("hy4.1-flash-free upstream/free wrong: %+v", m)
	}
	if m, _ := findModel(got, "hy4.1-flash"); m.UpstreamID != "hy4.1-flash-paid" || m.Free == nil || *m.Free {
		t.Fatalf("hy4.1-flash normal upstream/free wrong: %+v", m)
	}
	if m, _ := findModel(got, "deepseek-v4.1-flash"); m.UpstreamID != "deepseek-v4.1-flash-sg" {
		t.Fatalf("deepseek normal must map to -sg paid: %+v", m)
	}
	if m, _ := findModel(got, "deepseek-v4.1-flash-free"); m.UpstreamID != "deepseek-v4.1-flash" {
		t.Fatalf("deepseek free must map to free base: %+v", m)
	}
	if m, _ := findModel(got, "kimi-k3.2-flash"); m.UpstreamID != "kimi-k3.2-flash" {
		t.Fatalf("duplicate paid family must prefer base upstream: %+v", m)
	}
	if m, _ := findModel(got, "quick-answer-free"); m.UpstreamID != "quick-answer" {
		t.Fatalf("free-only upstream mapping wrong: %+v", m)
	}
	if m, _ := findModel(got, "hy4-flash"); m.UpstreamID != "hy4-flash-free" {
		t.Fatalf("suffix free with paid credits must be normal and map raw: %+v", m)
	}
	aliases := ModelAliases(got)
	if aliases["hy4.1-flash-free"] != "hy4.1-flash" || aliases["hy4.1-flash"] != "hy4.1-flash-paid" || aliases["deepseek-v4.1-flash"] != "deepseek-v4.1-flash-sg" {
		t.Fatalf("aliases wrong: %+v", aliases)
	}
	if _, ok := aliases["kimi-k3.2-flash-paid"]; ok {
		t.Fatal("aliases must not include hidden variants")
	}
}

func TestCanonicalizeModelsDeterministicAndIdempotent(t *testing.T) {
	paid := 0.29
	notFree := false
	zero := 0.0
	free := true
	raw := []Model{
		{ID: "foo-free", UpstreamID: "foo-free", CreditMultiplier: &zero, Free: &free},
		{ID: "bar", UpstreamID: "bar", CreditMultiplier: &paid, Free: &notFree},
		{ID: "foo-paid", UpstreamID: "foo-paid", CreditMultiplier: &paid, Free: &notFree},
	}
	first := CanonicalizeModels(raw)
	firstIDs := make([]string, 0, len(first))
	for i := 0; i < 20; i++ {
		got := CanonicalizeModels(raw)
		ids := make([]string, 0, len(got))
		for _, m := range got {
			ids = append(ids, m.ID)
		}
		if i == 0 {
			firstIDs = ids
		}
		if len(ids) != len(firstIDs) {
			t.Fatalf("run %d ids=%v want %v", i, ids, firstIDs)
		}
		for j := range ids {
			if ids[j] != firstIDs[j] {
				t.Fatalf("run %d non-deterministic order: %v vs %v", i, ids, firstIDs)
			}
		}
	}
	if want := []string{"foo-free", "bar", "foo"}; len(firstIDs) != len(want) || firstIDs[0] != want[0] || firstIDs[1] != want[1] || firstIDs[2] != want[2] {
		t.Fatalf("order=%v want %v", firstIDs, want)
	}
	again := CanonicalizeModels(first)
	if len(again) != len(first) {
		t.Fatalf("idempotent len=%d want %d", len(again), len(first))
	}
	for i := range first {
		if again[i].ID != first[i].ID || again[i].UpstreamID != first[i].UpstreamID || again[i].IsFree() != first[i].IsFree() {
			t.Fatalf("not idempotent at %d: %+v -> %+v", i, first[i], again[i])
		}
	}
}
