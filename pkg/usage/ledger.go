package usage

import (
	"sort"
	"time"
)

// LedgerEntry is the usage one assistant message recorded for one model. The
// ledger is the only record of when usage happened: session counters hold
// running totals without timestamps.
type LedgerEntry struct {
	Time    time.Time `json:"ts"`
	Session string    `json:"session"`
	Model   string    `json:"model"`
	Totals
}

// DayTotals is the usage of one calendar day.
type DayTotals struct {
	// Date is the day as YYYY-MM-DD in the location passed to DailyTotals.
	Date string `json:"date"`
	Totals
	// Models splits the day by model, largest first.
	Models []ModelTotals `json:"models,omitempty"`
}

// DateLayout formats the Date of a DayTotals.
const DateLayout = "2006-01-02"

// Rollup accumulates ledger entries into overall, per-model, and per-day
// totals one entry at a time, so a report never holds the entries themselves.
type Rollup struct {
	// Summary is the overall usage and its per-model split. Models is ordered
	// by Rollup.Models.
	Summary
	loc  *time.Location
	days map[string]*Summary
}

// NewRollup returns a Rollup that assigns entries to calendar days in loc.
func NewRollup(loc *time.Location) *Rollup {
	return &Rollup{loc: loc, days: make(map[string]*Summary)}
}

// Add counts one entry.
func (r *Rollup) Add(e LedgerEntry) {
	r.Totals.Merge(e.Totals)
	r.row(e.Model).Merge(e.Totals)

	date := e.Time.In(r.loc).Format(DateLayout)
	day, ok := r.days[date]
	if !ok {
		day = &Summary{}
		r.days[date] = day
	}
	day.Totals.Merge(e.Totals)
	day.row(e.Model).Merge(e.Totals)
}

// Models returns the usage per model, largest consumer first.
func (r *Rollup) Models() []ModelTotals {
	r.SortModels()
	return r.Summary.Models
}

// Daily returns the usage per calendar day, oldest day first, each split by
// model. Days without entries are left out.
func (r *Rollup) Daily() []DayTotals {
	days := make([]DayTotals, 0, len(r.days))
	for date, day := range r.days {
		day.SortModels()
		days = append(days, DayTotals{Date: date, Totals: day.Totals, Models: day.Models})
	}
	sort.Slice(days, func(i, j int) bool { return days[i].Date < days[j].Date })
	return days
}
