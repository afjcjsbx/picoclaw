package cron

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/afjcjsbx/picoclaw/pkg/redact"
)

func readPersistedCronJobs(t *testing.T, path string) []CronJob {
	t.Helper()
	store, err := readStoreFile(path)
	if err != nil {
		t.Fatalf("read store: %v", err)
	}
	return store.Jobs
}

func TestSanitizeCronErrorLeavesShortTextIntact(t *testing.T) {
	if got := sanitizeCronError(nil); got != "" {
		t.Fatalf("nil error sanitized to %q, want empty", got)
	}

	const msg = "provider returned 503 Service Unavailable"
	if got := sanitizeCronError(errors.New(msg)); got != msg {
		t.Fatalf("short error changed: %q", got)
	}
}

func TestSanitizeCronErrorRedactsCredentials(t *testing.T) {
	const key = "test-api-credential-123456"
	const password = "supersecretpassword"
	msg := fmt.Sprintf(
		"request failed: api_key=%s url=https://user:%s@example.com/v1",
		key,
		password,
	)

	got := sanitizeCronError(errors.New(msg))
	if strings.Contains(got, key) || strings.Contains(got, password) {
		t.Fatalf("credential survived sanitization: %q", got)
	}
	if !strings.Contains(got, redact.Marker) {
		t.Fatalf("expected the redaction marker, got %q", got)
	}
}

func TestSanitizeCronErrorTruncatesLongText(t *testing.T) {
	msg := "root cause: " + strings.Repeat("upstream request failed: ", 200)

	got := sanitizeCronError(errors.New(msg))
	if len(got) > maxCronErrorBytes {
		t.Fatalf("sanitized error is %d bytes, want at most %d", len(got), maxCronErrorBytes)
	}
	if !strings.HasSuffix(got, cronErrorTruncatedSuffix) {
		t.Fatalf("truncated error is missing the marker: %q", got)
	}
	if !strings.HasPrefix(got, "root cause: upstream request failed") {
		t.Fatalf("truncated error lost its beginning: %q", got)
	}
}

func TestSanitizeCronErrorDropsTokenFragmentAtCut(t *testing.T) {
	// The cut falls inside one long token: keeping the prefix would persist a
	// fragment of a possible credential, so the whole token is dropped.
	msg := "token=" + strings.Repeat("A1b2", 1000)

	got := sanitizeCronError(errors.New(msg))
	if got != cronErrorTruncatedSuffix {
		t.Fatalf("token fragment survived sanitization: %q", got)
	}
}

func TestSanitizeCronErrorKeepsValidUTF8(t *testing.T) {
	msg := strings.Repeat("è", 2000)

	got := sanitizeCronError(errors.New(msg))
	if !utf8.ValidString(got) {
		t.Fatalf("sanitized error is not valid UTF-8: %q", got)
	}
	if len(got) > maxCronErrorBytes {
		t.Fatalf("sanitized error is %d bytes, want at most %d", len(got), maxCronErrorBytes)
	}
}

func TestCronService_SanitizesErrorsLoadedFromStore(t *testing.T) {
	const secret = "legacy-secret-token-1234567890"
	path := filepath.Join(t.TempDir(), "cron", "jobs.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}

	everyMS := time.Hour.Milliseconds()
	raw := CronStore{Version: 1, Jobs: []CronJob{{
		ID:       "legacy",
		Name:     "Legacy",
		Enabled:  false,
		Schedule: CronSchedule{Kind: "every", EveryMS: &everyMS},
		State: CronJobState{
			LastStatus: "error",
			LastError:  "api_key=" + secret + strings.Repeat(" detail", 500),
			RunHistory: []CronRunRecord{{
				Status: "error",
				Error:  "api_key=" + secret,
			}},
		},
	}}}
	data, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}

	cs := NewCronService(path, nil)
	job, ok := cs.GetJob("legacy")
	if !ok {
		t.Fatal("legacy job not loaded")
	}
	if strings.Contains(job.State.LastError, secret) {
		t.Fatalf("legacy credential still in lastError: %q", job.State.LastError)
	}
	if len(job.State.LastError) > maxCronErrorBytes {
		t.Fatalf("legacy lastError is %d bytes, want at most %d", len(job.State.LastError), maxCronErrorBytes)
	}
	if !strings.HasSuffix(job.State.LastError, cronErrorTruncatedSuffix) {
		t.Fatalf("legacy lastError is not marked as truncated: %q", job.State.LastError)
	}
	if strings.Contains(job.State.RunHistory[0].Error, secret) {
		t.Fatalf("legacy credential still in run history: %q", job.State.RunHistory[0].Error)
	}

	// Startup saves the store, so the cleaned values replace the legacy text
	// on disk instead of only in memory.
	if err := cs.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	cs.Stop()

	onDisk := readPersistedCronJobs(t, path)
	if len(onDisk) != 1 {
		t.Fatalf("%d job(s) on disk, want 1", len(onDisk))
	}
	if strings.Contains(onDisk[0].State.LastError, secret) {
		t.Fatalf("legacy credential persisted to disk: %q", onDisk[0].State.LastError)
	}
	if onDisk[0].State.LastError != job.State.LastError {
		t.Fatalf("on-disk lastError %q differs from memory %q", onDisk[0].State.LastError, job.State.LastError)
	}
}

func TestCronService_PersistsSanitizedHandlerErrors(t *testing.T) {
	const secret = "super-secret-api-key-123456"
	cs, path := setupService(t, func(*CronJob) (string, error) {
		return "", fmt.Errorf(
			"provider request failed: api_key=%s body=%s",
			secret,
			strings.Repeat("upstream failure detail ", 200),
		)
	})
	if err := cs.Start(); err != nil {
		t.Fatalf("Start failed: %v", err)
	}

	everyMS := time.Hour.Milliseconds()
	job, err := cs.AddJob(
		"Failing",
		CronSchedule{Kind: "every", EveryMS: &everyMS},
		"msg",
		"cli",
		"direct",
	)
	if err != nil {
		t.Fatalf("AddJob failed: %v", err)
	}

	if err := cs.RunJob(job.ID); err != nil {
		t.Fatalf("RunJob failed: %v", err)
	}
	waitIdle(t, cs, job.ID)

	got, ok := cs.GetJob(job.ID)
	if !ok {
		t.Fatal("job not found")
	}
	if got.State.LastStatus != "error" {
		t.Fatalf("last status = %q, want error", got.State.LastStatus)
	}
	if strings.Contains(got.State.LastError, secret) {
		t.Fatalf("credential persisted in lastError: %q", got.State.LastError)
	}
	if len(got.State.LastError) > maxCronErrorBytes {
		t.Fatalf("lastError is %d bytes, want at most %d", len(got.State.LastError), maxCronErrorBytes)
	}
	if !strings.HasSuffix(got.State.LastError, cronErrorTruncatedSuffix) {
		t.Fatalf("lastError is not marked as truncated: %q", got.State.LastError)
	}
	if len(got.State.RunHistory) != 1 {
		t.Fatalf("history length = %d, want 1", len(got.State.RunHistory))
	}
	if got.State.RunHistory[0].Error != got.State.LastError {
		t.Fatalf(
			"history error %q differs from lastError %q",
			got.State.RunHistory[0].Error,
			got.State.LastError,
		)
	}

	onDisk := readPersistedCronJobs(t, path)
	if len(onDisk) != 1 {
		t.Fatalf("%d job(s) on disk, want 1", len(onDisk))
	}
	if onDisk[0].State.LastError != got.State.LastError {
		t.Fatalf("on-disk lastError %q differs from memory %q", onDisk[0].State.LastError, got.State.LastError)
	}
	if onDisk[0].State.RunHistory[0].Error != got.State.LastError {
		t.Fatalf("on-disk history still holds the raw error: %q", onDisk[0].State.RunHistory[0].Error)
	}
}
