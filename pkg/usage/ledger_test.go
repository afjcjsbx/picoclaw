package usage

import (
	"testing"
	"time"
)

func TestRollupGroupsByLocalDay(t *testing.T) {
	loc := time.FixedZone("plus2", 2*60*60)
	at := func(day, hour int) time.Time { return time.Date(2026, 11, day, hour, 0, 0, 0, time.UTC) }
	entry := func(ts time.Time, model string, tokens int) LedgerEntry {
		return LedgerEntry{Time: ts, Model: model, Totals: Totals{TotalTokens: tokens}}
	}

	rollup := NewRollup(loc)
	for _, e := range []LedgerEntry{
		entry(at(21, 10), "a", 5),
		entry(at(20, 23), "b", 7), // 01:00 on the 21st in plus2
		entry(at(20, 10), "a", 3),
	} {
		rollup.Add(e)
	}
	days := rollup.Daily()

	if len(days) != 2 || days[0].Date != "2026-11-20" || days[1].Date != "2026-11-21" {
		t.Fatalf("days = %+v, want 20th then 21st", days)
	}
	if days[0].TotalTokens != 3 || days[1].TotalTokens != 12 {
		t.Errorf("totals = %d, %d; want 3 and 12", days[0].TotalTokens, days[1].TotalTokens)
	}
	if m := days[1].Models; len(m) != 2 || m[0].Model != "b" || m[0].TotalTokens != 7 || m[1].Model != "a" {
		t.Errorf("21st models = %+v, want b (7) then a (5)", m)
	}
}

func TestRollupSumsAndSortsModels(t *testing.T) {
	rollup := NewRollup(time.UTC)
	for _, e := range []LedgerEntry{
		{Model: "small", Totals: Totals{TotalTokens: 5}},
		{Model: "big", Totals: Totals{TotalTokens: 7}},
		{Model: "small", Totals: Totals{TotalTokens: 5}},
	} {
		rollup.Add(e)
	}
	models := rollup.Models()
	if rollup.TotalTokens != 17 {
		t.Errorf("total = %d, want 17", rollup.TotalTokens)
	}
	if len(models) != 2 || models[0].Model != "small" || models[0].TotalTokens != 10 {
		t.Fatalf("models = %+v, want small (10) first", models)
	}
}
