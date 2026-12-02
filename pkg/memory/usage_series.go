package memory

import (
	"fmt"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/sipeed/picoclaw/pkg/usage"
)

// UsageBucket is the usage of one time bucket, split by model. Key is the
// bucket identifier: "2006-01-02" for a day, "2006-W01" for an ISO week, and
// "2006-01" for a month.
type UsageBucket struct {
	Key     string
	Summary usage.Summary
}

// UsageSeries is the usage of every session stored under a set of directories,
// bucketed by day, week, and month. Totals and the per-model ranking cover the
// same records as the buckets, so the buckets sum to the totals. Records
// without a usable timestamp are skipped and contribute to no bucket.
type UsageSeries struct {
	Totals usage.Summary
	Days   []UsageBucket
	Weeks  []UsageBucket
	Months []UsageBucket
}

// ReadSessionUsageSeries buckets the usage of every session stored under dirs by
// the day, week, and month of each usage-bearing message's timestamp. It only
// reads: it never repairs or rewrites files, so it can run while a gateway is
// writing to the same directories.
//
// The cumulative counters in a session's metadata carry no timestamp, so the
// series is always summed from the per-message records in the session files. A
// message copied into two files by an old alias promotion is counted once, the
// same way ReadSessionUsage counts it.
func ReadSessionUsageSeries(dirs []string) (UsageSeries, error) {
	var files []sessionFile
	for _, dir := range dirs {
		fs, err := readSessionFiles(dir)
		if err != nil {
			return UsageSeries{}, err
		}
		files = append(files, fs...)
	}
	sortForUsage(files)

	var series UsageSeries
	countedBy := make(map[string]string)
	days := make(map[string]*usage.Summary)
	weeks := make(map[string]*usage.Summary)
	months := make(map[string]*usage.Summary)

	for _, f := range files {
		owner := f.jsonlPath
		err := eachUsageRecord(f.jsonlPath, func(rec usageRecord) {
			ts, ok := parseUsageTime(rec.CreatedAt)
			if !ok {
				return
			}
			id := rec.CreatedAt
			if prev, seen := countedBy[id]; seen && prev != owner {
				return
			}
			countedBy[id] = owner

			series.Totals.AddMessage(rec.ModelName, *rec.Usage)
			addUsageBucket(days, ts.Format("2006-01-02"), rec)
			year, week := ts.ISOWeek()
			addUsageBucket(weeks, fmt.Sprintf("%04d-W%02d", year, week), rec)
			addUsageBucket(months, ts.Format("2006-01"), rec)
		})
		if err != nil {
			log.Printf("memory: cannot sum usage series of %s: %v", f.jsonlPath, err)
		}
	}

	series.Totals.SortModels()
	series.Days = sortedUsageBuckets(days)
	series.Weeks = sortedUsageBuckets(weeks)
	series.Months = sortedUsageBuckets(months)
	return series, nil
}

// addUsageBucket folds one record into the summary of a bucket, creating it on
// first use.
func addUsageBucket(buckets map[string]*usage.Summary, key string, rec usageRecord) {
	summary, ok := buckets[key]
	if !ok {
		summary = &usage.Summary{}
		buckets[key] = summary
	}
	summary.AddMessage(rec.ModelName, *rec.Usage)
}

// sortedUsageBuckets returns the buckets ordered by key, with the models of
// each bucket ordered by total tokens.
func sortedUsageBuckets(buckets map[string]*usage.Summary) []UsageBucket {
	keys := make([]string, 0, len(buckets))
	for key := range buckets {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	out := make([]UsageBucket, 0, len(keys))
	for _, key := range keys {
		summary := buckets[key]
		summary.SortModels()
		out = append(out, UsageBucket{Key: key, Summary: *summary})
	}
	return out
}

// parseUsageTime reads a persisted created_at timestamp. RFC3339 is the format
// the store writes; the other layouts cover records written by older versions.
func parseUsageTime(value string) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	layouts := []string{
		time.RFC3339,
		time.RFC3339Nano,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if ts, err := time.Parse(layout, value); err == nil {
			return ts, true
		}
	}
	return time.Time{}, false
}
