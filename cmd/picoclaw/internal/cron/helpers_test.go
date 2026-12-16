package cron

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	cronpkg "github.com/afjcjsbx/picoclaw/pkg/cron"
)

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()

	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() error = %v", err)
	}
	os.Stdout = w

	fn()

	_ = w.Close()
	os.Stdout = oldStdout
	defer r.Close()

	var buf bytes.Buffer
	if _, err := io.Copy(&buf, r); err != nil {
		t.Fatalf("io.Copy() error = %v", err)
	}
	return buf.String()
}

func TestCronListShowsJobTimezone(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "cron", "jobs.json")
	cs := cronpkg.NewCronService(storePath, nil)
	job, err := cs.AddJob(
		"tokyo",
		cronpkg.CronSchedule{Kind: "cron", Expr: "0 9 * * *", TZ: "Asia/Tokyo"},
		"msg",
		"",
		"",
	)
	if err != nil {
		t.Fatalf("AddJob() error = %v", err)
	}
	if job.State.NextRunAtMS == nil {
		t.Fatal("job has no next run")
	}

	out := captureStdout(t, func() {
		cronListCmd(storePath)
	})
	if !strings.Contains(out, "0 9 * * * (Asia/Tokyo)") {
		t.Fatalf("list output = %q, want it to show the job timezone", out)
	}

	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatalf("LoadLocation() error = %v", err)
	}
	want := time.UnixMilli(*job.State.NextRunAtMS).In(tokyo).Format("2006-01-02 15:04")
	if !strings.Contains(out, "Next run: "+want) {
		t.Fatalf("list output = %q, want next run in Asia/Tokyo %q", out, want)
	}
}

func TestCronSetJobEnabledReportsActualState(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "cron", "jobs.json")
	cs := cronpkg.NewCronService(storePath, nil)
	everyMS := int64(60_000)
	job, err := cs.AddJob("nightly", cronpkg.CronSchedule{Kind: "every", EveryMS: &everyMS}, "msg", "", "")
	if err != nil {
		t.Fatalf("AddJob() error = %v", err)
	}

	disabled := captureStdout(t, func() {
		cronSetJobEnabled(storePath, job.ID, false)
	})
	if !strings.Contains(disabled, "disabled") {
		t.Fatalf("disable output = %q, want it to mention disabled", disabled)
	}
	if strings.Contains(disabled, "enabled") {
		t.Fatalf("disable output = %q, must not claim the job is enabled", disabled)
	}

	enabled := captureStdout(t, func() {
		cronSetJobEnabled(storePath, job.ID, true)
	})
	if !strings.Contains(enabled, "enabled") {
		t.Fatalf("enable output = %q, want it to mention enabled", enabled)
	}
}
