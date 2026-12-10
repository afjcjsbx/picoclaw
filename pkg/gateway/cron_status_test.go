package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sipeed/picoclaw/pkg/cron"
)

func newCronTestService(t *testing.T) *cron.CronService {
	t.Helper()
	storePath := filepath.Join(t.TempDir(), "cron", "jobs.json")
	cs := cron.NewCronService(storePath, nil)
	if err := cs.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	t.Cleanup(cs.Stop)
	return cs
}

func newCronTestMux(cs *cron.CronService) *http.ServeMux {
	getCron := func() *cron.CronService { return cs }
	handler := cronHandler(getCron)
	mux := http.NewServeMux()
	mux.Handle(cronJobsPath, handler)
	mux.Handle(cronJobsPrefix, handler)
	return mux
}

func TestCronStatusHandlersListJobs(t *testing.T) {
	cs := newCronTestService(t)
	everyMS := time.Hour.Milliseconds()
	job, err := cs.AddJob(
		"Hourly",
		cron.CronSchedule{Kind: "every", EveryMS: &everyMS},
		"msg",
		"cli",
		"direct",
	)
	if err != nil {
		t.Fatalf("AddJob() error = %v", err)
	}
	if updated := cs.EnableJob(job.ID, false); updated == nil {
		t.Fatal("EnableJob() returned nil")
	}

	recorder := httptest.NewRecorder()
	newCronTestMux(cs).ServeHTTP(
		recorder,
		httptest.NewRequest(http.MethodGet, cronJobsPath, nil),
	)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	var response cronJobsResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if !response.RuntimeAvailable || len(response.Jobs) != 1 {
		t.Fatalf("response = %+v", response)
	}
	if response.Jobs[0].ID != job.ID || response.Jobs[0].Enabled {
		t.Fatalf("job = %+v, want disabled %s", response.Jobs[0], job.ID)
	}
}

func TestCronStatusHandlersToggleAndDelete(t *testing.T) {
	cs := newCronTestService(t)
	everyMS := time.Hour.Milliseconds()
	job, err := cs.AddJob(
		"Toggle",
		cron.CronSchedule{Kind: "every", EveryMS: &everyMS},
		"msg",
		"cli",
		"direct",
	)
	if err != nil {
		t.Fatalf("AddJob() error = %v", err)
	}
	mux := newCronTestMux(cs)

	recorder := httptest.NewRecorder()
	mux.ServeHTTP(
		recorder,
		httptest.NewRequest(
			http.MethodPatch,
			cronJobsPath+"/"+job.ID,
			strings.NewReader(`{"enabled":false}`),
		),
	)
	if recorder.Code != http.StatusOK {
		t.Fatalf("PATCH status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	var updated cron.CronJob
	if err := json.Unmarshal(recorder.Body.Bytes(), &updated); err != nil {
		t.Fatalf("Unmarshal() error = %v", err)
	}
	if updated.Enabled || updated.State.NextRunAtMS != nil {
		t.Fatalf("updated job = %+v, want paused", updated)
	}

	recorder = httptest.NewRecorder()
	mux.ServeHTTP(
		recorder,
		httptest.NewRequest(http.MethodPatch, cronJobsPath+"/"+job.ID, strings.NewReader(`{}`)),
	)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("PATCH missing enabled status = %d, want 400", recorder.Code)
	}

	recorder = httptest.NewRecorder()
	mux.ServeHTTP(
		recorder,
		httptest.NewRequest(http.MethodDelete, cronJobsPath+"/"+job.ID, nil),
	)
	if recorder.Code != http.StatusOK {
		t.Fatalf("DELETE status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if _, ok := cs.GetJob(job.ID); ok {
		t.Fatal("job still present after delete")
	}
}

func TestCronStatusHandlersRunJob(t *testing.T) {
	cs := newCronTestService(t)
	everyMS := time.Hour.Milliseconds()
	job, err := cs.AddJob(
		"Run",
		cron.CronSchedule{Kind: "every", EveryMS: &everyMS},
		"msg",
		"cli",
		"direct",
	)
	if err != nil {
		t.Fatalf("AddJob() error = %v", err)
	}

	recorder := httptest.NewRecorder()
	newCronTestMux(cs).ServeHTTP(
		recorder,
		httptest.NewRequest(http.MethodPost, cronJobsPath+"/"+job.ID+"/run", nil),
	)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		current, ok := cs.GetJob(job.ID)
		if ok && current.State.LastStatus != "" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("manual run was not recorded")
}

func TestCronStatusHandlersRunJobBusy(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "cron", "jobs.json")
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseOnce)

	cs := cron.NewCronService(storePath, func(job *cron.CronJob) (string, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return "ok", nil
	})
	cs.SetMaxConcurrent(1)
	if err := cs.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	t.Cleanup(cs.Stop)

	everyMS := time.Hour.Milliseconds()
	first, err := cs.AddJob(
		"First",
		cron.CronSchedule{Kind: "every", EveryMS: &everyMS},
		"msg",
		"cli",
		"direct",
	)
	if err != nil {
		t.Fatalf("AddJob() error = %v", err)
	}
	second, err := cs.AddJob(
		"Second",
		cron.CronSchedule{Kind: "every", EveryMS: &everyMS},
		"msg",
		"cli",
		"direct",
	)
	if err != nil {
		t.Fatalf("AddJob() error = %v", err)
	}

	if err := cs.RunJob(first.ID); err != nil {
		t.Fatalf("RunJob() error = %v", err)
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("first job never started")
	}

	recorder := httptest.NewRecorder()
	newCronTestMux(cs).ServeHTTP(
		recorder,
		httptest.NewRequest(http.MethodPost, cronJobsPath+"/"+second.ID+"/run", nil),
	)
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429 (body %s)", recorder.Code, recorder.Body.String())
	}
}

func TestCronStatusHandlersUnknownJob(t *testing.T) {
	cs := newCronTestService(t)
	mux := newCronTestMux(cs)

	tests := []struct {
		method string
		path   string
		body   string
	}{
		{method: http.MethodPost, path: cronJobsPath + "/missing/run"},
		{method: http.MethodPatch, path: cronJobsPath + "/missing", body: `{"enabled":true}`},
		{method: http.MethodDelete, path: cronJobsPath + "/missing"},
	}
	for _, tt := range tests {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(
			recorder,
			httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body)),
		)
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("%s %s status = %d, want 404 (body %s)", tt.method, tt.path, recorder.Code, recorder.Body.String())
		}
	}
}
