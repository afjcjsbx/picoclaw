package cron

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAddJobRejectsInvalidSchedules(t *testing.T) {
	cases := map[string]CronSchedule{
		"missing kind":            {},
		"unknown kind":            {Kind: "sometimes"},
		"every without interval":  {Kind: "every"},
		"every zero":              {Kind: "every", EveryMS: int64Ptr(0)},
		"every negative":          {Kind: "every", EveryMS: int64Ptr(-1)},
		"cron without expression": {Kind: "cron"},
		"cron blank expression":   {Kind: "cron", Expr: "   "},
		"cron malformed":          {Kind: "cron", Expr: "not a cron"},
		"cron bad timezone":       {Kind: "cron", Expr: "*/5 * * * *", TZ: "Mars/Olympus"},
		"at without timestamp":    {Kind: "at"},
		"at in the past":          {Kind: "at", AtMS: int64Ptr(time.Now().Add(-time.Minute).UnixMilli())},
	}

	for name, schedule := range cases {
		t.Run(name, func(t *testing.T) {
			storePath := filepath.Join(t.TempDir(), "jobs.json")
			cs := NewCronService(storePath, nil)

			if _, err := cs.AddJob("bad", schedule, "msg", "", ""); err == nil {
				t.Fatalf("AddJob() accepted invalid schedule %+v", schedule)
			}
			if jobs := cs.ListJobs(true); len(jobs) != 0 {
				t.Fatalf("invalid job was stored: %+v", jobs)
			}
		})
	}
}

func TestAddJobAcceptsValidSchedules(t *testing.T) {
	every := int64(60_000)
	at := time.Now().Add(time.Hour).UnixMilli()
	cases := map[string]CronSchedule{
		"every":        {Kind: "every", EveryMS: &every},
		"cron":         {Kind: "cron", Expr: "*/5 * * * *"},
		"cron with tz": {Kind: "cron", Expr: "0 9 * * *", TZ: "Europe/Rome"},
		"one time at":  {Kind: "at", AtMS: &at},
	}

	for name, schedule := range cases {
		t.Run(name, func(t *testing.T) {
			storePath := filepath.Join(t.TempDir(), "jobs.json")
			cs := NewCronService(storePath, nil)

			job, err := cs.AddJob("ok", schedule, "msg", "", "")
			if err != nil {
				t.Fatalf("AddJob() error = %v", err)
			}
			if job == nil || job.ID == "" {
				t.Fatalf("AddJob() returned %+v, want a stored job", job)
			}
		})
	}
}

func TestAddJobInvalidCronErrorMentionsExpression(t *testing.T) {
	cs := NewCronService(filepath.Join(t.TempDir(), "jobs.json"), nil)

	_, err := cs.AddJob("bad", CronSchedule{Kind: "cron", Expr: "not a cron"}, "msg", "", "")
	if err == nil {
		t.Fatal("AddJob() accepted an invalid cron expression")
	}
	if !strings.Contains(err.Error(), "not a cron") {
		t.Fatalf("error %q does not mention the rejected expression", err)
	}
}

func TestUpdateJobRejectsInvalidSchedules(t *testing.T) {
	cases := map[string]CronSchedule{
		"cron malformed":    {Kind: "cron", Expr: "not a cron"},
		"cron bad timezone": {Kind: "cron", Expr: "*/5 * * * *", TZ: "Mars/Olympus"},
		"at in the past":    {Kind: "at", AtMS: int64Ptr(time.Now().Add(-time.Minute).UnixMilli())},
	}

	for name, schedule := range cases {
		t.Run(name, func(t *testing.T) {
			cs := NewCronService(filepath.Join(t.TempDir(), "jobs.json"), nil)
			every := int64(60_000)
			job, err := cs.AddJob("job", CronSchedule{Kind: "every", EveryMS: &every}, "msg", "", "")
			if err != nil {
				t.Fatalf("AddJob() error = %v", err)
			}

			job.Schedule = schedule
			if err := cs.UpdateJob(job); err == nil {
				t.Fatalf("UpdateJob() accepted invalid schedule %+v", schedule)
			}

			stored, ok := cs.GetJob(job.ID)
			if !ok {
				t.Fatal("job disappeared after rejected update")
			}
			if stored.Schedule.Kind != "every" || stored.Schedule.EveryMS == nil {
				t.Fatalf("rejected update changed the stored schedule: %+v", stored.Schedule)
			}
			if stored.State.NextRunAtMS == nil {
				t.Fatal("rejected update left the job without a next run")
			}
		})
	}
}

func TestUpdateJobRejectsScheduleWithoutNextRun(t *testing.T) {
	cs := NewCronService(filepath.Join(t.TempDir(), "jobs.json"), nil)
	every := int64(60_000)
	job, err := cs.AddJob("job", CronSchedule{Kind: "every", EveryMS: &every}, "msg", "", "")
	if err != nil {
		t.Fatalf("AddJob() error = %v", err)
	}

	// Structurally valid but the year already elapsed: gronx cannot produce a
	// next run, so persisting it would create an enabled job with no next run.
	job.Schedule = CronSchedule{Kind: "cron", Expr: "0 0 1 1 * 2020"}
	if err := validateCronSchedule(job.Schedule); err != nil {
		t.Fatalf("expected schedule to pass structural validation, got %v", err)
	}
	if next := cs.computeNextRun(&job.Schedule, time.Now().UnixMilli()); next != nil {
		t.Fatalf("expected exhausted schedule to have no next run, got %d", *next)
	}
	if err := cs.UpdateJob(job); err == nil {
		t.Fatal("UpdateJob() accepted a schedule without a next run")
	}

	stored, ok := cs.GetJob(job.ID)
	if !ok {
		t.Fatal("job disappeared after rejected update")
	}
	if stored.Schedule.Kind != "every" || stored.State.NextRunAtMS == nil {
		t.Fatalf("rejected update changed the stored job: %+v", stored)
	}
}

func TestEnableJobRejectsExpiredOneTimeJob(t *testing.T) {
	cs := NewCronService(filepath.Join(t.TempDir(), "jobs.json"), nil)
	at := time.Now().Add(time.Hour).UnixMilli()
	job, err := cs.AddJob("once", CronSchedule{Kind: "at", AtMS: &at}, "msg", "", "")
	if err != nil {
		t.Fatalf("AddJob() error = %v", err)
	}
	if _, err := cs.EnableJob(job.ID, false); err != nil {
		t.Fatalf("EnableJob(false) error = %v", err)
	}

	// Simulate a legacy store entry whose one-time instant already elapsed.
	cs.mu.Lock()
	past := time.Now().Add(-time.Hour).UnixMilli()
	cs.store.Jobs[0].Schedule.AtMS = &past
	cs.mu.Unlock()

	if _, err := cs.EnableJob(job.ID, true); err == nil {
		t.Fatal("EnableJob(true) enabled an expired one-time job")
	}
	stored, ok := cs.GetJob(job.ID)
	if !ok {
		t.Fatal("job disappeared after rejected enable")
	}
	if stored.Enabled || stored.State.NextRunAtMS != nil {
		t.Fatalf("rejected enable left a zombie job: %+v", stored)
	}
}

func TestCronScheduleLocation(t *testing.T) {
	rome, err := time.LoadLocation("Europe/Rome")
	if err != nil {
		t.Fatalf("LoadLocation(Europe/Rome) error = %v", err)
	}

	tests := []struct {
		name     string
		schedule CronSchedule
		want     *time.Location
	}{
		{
			name:     "cron with zone",
			schedule: CronSchedule{Kind: "cron", Expr: "0 9 * * *", TZ: "Europe/Rome"},
			want:     rome,
		},
		{
			name:     "cron without zone",
			schedule: CronSchedule{Kind: "cron", Expr: "0 9 * * *"},
			want:     time.Local,
		},
		{
			name:     "cron with invalid zone falls back to local",
			schedule: CronSchedule{Kind: "cron", Expr: "0 9 * * *", TZ: "Mars/Olympus"},
			want:     time.Local,
		},
		{
			name:     "every ignores zone",
			schedule: CronSchedule{Kind: "every", EveryMS: int64Ptr(60_000), TZ: "Europe/Rome"},
			want:     time.Local,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.schedule.Location(); got.String() != tt.want.String() {
				t.Fatalf("Location() = %v, want %v", got, tt.want)
			}
		})
	}
}
