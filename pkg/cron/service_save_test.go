package cron

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// blockedStorePath returns a store path whose parent is a regular file, so
// every atomic save fails with ENOTDIR on all platforms.
func blockedStorePath(t *testing.T) string {
	t.Helper()
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("blocker"), 0o600); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	return filepath.Join(blocker, "jobs.json")
}

// A failed pre-run save must not execute the job: the occurrence could not be
// recorded, so it is retried on the next scheduler tick instead.
func TestCronService_CheckJobsSkipsRunWhenPreRunSaveFails(t *testing.T) {
	var calls atomic.Int32
	cs, path := setupService(t, func(*CronJob) (string, error) {
		calls.Add(1)
		return "ok", nil
	})
	// Drive the scheduler by hand instead of starting its goroutine.
	cs.running = true

	everyMS := time.Hour.Milliseconds()
	job, err := cs.AddJob("Due", CronSchedule{Kind: "every", EveryMS: &everyMS}, "msg", "cli", "direct")
	if err != nil {
		t.Fatalf("AddJob failed: %v", err)
	}

	past := time.Now().UnixMilli() - 1
	cs.mu.Lock()
	cs.store.Jobs[0].State.NextRunAtMS = &past
	cs.mu.Unlock()

	cs.storePath = blockedStorePath(t)
	cs.checkJobs()

	if got := calls.Load(); got != 0 {
		t.Fatalf("job ran %d time(s) without a recorded occurrence", got)
	}
	cs.mu.RLock()
	busy := len(cs.inFlight)
	cs.mu.RUnlock()
	if busy != 0 {
		t.Fatalf("%d job(s) left claimed after the failed save", busy)
	}
	stalled, ok := cs.GetJob(job.ID)
	if !ok {
		t.Fatal("job disappeared after the failed save")
	}
	if stalled.State.NextRunAtMS == nil || *stalled.State.NextRunAtMS != past {
		t.Fatalf("failed save advanced the schedule: %v, want %d", stalled.State.NextRunAtMS, past)
	}

	// Once the store is writable again the same occurrence runs.
	cs.storePath = path
	cs.checkJobs()
	waitIdle(t, cs, job.ID)

	if got := calls.Load(); got != 1 {
		t.Fatalf("job ran %d time(s) after retry, want 1", got)
	}
	ran, _ := cs.GetJob(job.ID)
	if ran.State.NextRunAtMS == nil || *ran.State.NextRunAtMS <= past {
		t.Fatalf("retried occurrence did not advance the schedule: %v", ran.State.NextRunAtMS)
	}
}

func TestCronService_AddJobKeepsStoreUnchangedWhenSaveFails(t *testing.T) {
	cs := NewCronService(blockedStorePath(t), nil)

	everyMS := time.Hour.Milliseconds()
	_, err := cs.AddJob("Unsaved", CronSchedule{Kind: "every", EveryMS: &everyMS}, "msg", "cli", "direct")
	if err == nil {
		t.Fatal("AddJob succeeded despite a failing store write")
	}
	if got := len(cs.ListJobs(true)); got != 0 {
		t.Fatalf("failed AddJob left %d job(s) in memory", got)
	}
}

func TestCronService_UpdateJobKeepsStoreUnchangedWhenSaveFails(t *testing.T) {
	cs, path := setupService(t, nil)

	everyMS := time.Hour.Milliseconds()
	job, err := cs.AddJob("Original", CronSchedule{Kind: "every", EveryMS: &everyMS}, "msg", "cli", "direct")
	if err != nil {
		t.Fatalf("AddJob failed: %v", err)
	}

	cs.storePath = blockedStorePath(t)
	changed, _ := cs.GetJob(job.ID)
	changed.Name = "Changed"
	if err := cs.UpdateJob(changed); err == nil {
		t.Fatal("UpdateJob succeeded despite a failing store write")
	}

	got, ok := cs.GetJob(job.ID)
	if !ok || got.Name != "Original" {
		t.Fatalf("failed UpdateJob changed memory: %+v", got)
	}
	if onDisk := readStoreJobs(t, path); len(onDisk) != 1 || onDisk[0].Name != "Original" {
		t.Fatalf("failed UpdateJob changed disk: %+v", onDisk)
	}

	cs.storePath = path
	if err := cs.UpdateJob(changed); err != nil {
		t.Fatalf("UpdateJob after recovery failed: %v", err)
	}
	if got, _ := cs.GetJob(job.ID); got.Name != "Changed" {
		t.Fatalf("recovered UpdateJob not persisted: %+v", got)
	}
}

func TestCronService_RemoveJobKeepsStoreUnchangedWhenSaveFails(t *testing.T) {
	cs, path := setupService(t, nil)

	everyMS := time.Hour.Milliseconds()
	job, err := cs.AddJob("Kept", CronSchedule{Kind: "every", EveryMS: &everyMS}, "msg", "cli", "direct")
	if err != nil {
		t.Fatalf("AddJob failed: %v", err)
	}

	cs.storePath = blockedStorePath(t)
	if cs.RemoveJob(job.ID) {
		t.Fatal("RemoveJob reported success despite a failing store write")
	}
	if _, ok := cs.GetJob(job.ID); !ok {
		t.Fatal("failed RemoveJob dropped the job from memory")
	}
	if onDisk := readStoreJobs(t, path); len(onDisk) != 1 || onDisk[0].ID != job.ID {
		t.Fatalf("failed RemoveJob changed disk: %+v", onDisk)
	}

	cs.storePath = path
	if !cs.RemoveJob(job.ID) {
		t.Fatal("RemoveJob after recovery reported failure")
	}
	if _, ok := cs.GetJob(job.ID); ok {
		t.Fatal("recovered RemoveJob left the job in memory")
	}
}

func TestCronService_EnableJobKeepsStoreUnchangedWhenSaveFails(t *testing.T) {
	cs, path := setupService(t, nil)

	everyMS := time.Hour.Milliseconds()
	job, err := cs.AddJob("Enabled", CronSchedule{Kind: "every", EveryMS: &everyMS}, "msg", "cli", "direct")
	if err != nil {
		t.Fatalf("AddJob failed: %v", err)
	}
	wantNext := *job.State.NextRunAtMS

	cs.storePath = blockedStorePath(t)
	if updated := cs.EnableJob(job.ID, false); updated != nil {
		t.Fatalf("EnableJob returned a job despite a failing store write: %+v", updated)
	}

	got, ok := cs.GetJob(job.ID)
	if !ok || !got.Enabled || got.State.NextRunAtMS == nil || *got.State.NextRunAtMS != wantNext {
		t.Fatalf("failed EnableJob changed memory: %+v", got)
	}

	cs.storePath = path
	if updated := cs.EnableJob(job.ID, false); updated == nil {
		t.Fatal("EnableJob after recovery returned nil")
	}
	if got, _ := cs.GetJob(job.ID); got.Enabled || got.State.NextRunAtMS != nil {
		t.Fatalf("recovered EnableJob not persisted: %+v", got)
	}
}

func readStoreJobs(t *testing.T, path string) []CronJob {
	t.Helper()
	store, err := readStoreFile(path)
	if err != nil {
		t.Fatalf("read store: %v", err)
	}
	return store.Jobs
}
