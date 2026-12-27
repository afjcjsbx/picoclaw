package cron

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/adhocore/gronx"

	"github.com/afjcjsbx/picoclaw/pkg/fileutil"
	"github.com/afjcjsbx/picoclaw/pkg/redact"
	"github.com/afjcjsbx/picoclaw/pkg/textutil"
)

type CronSchedule struct {
	Kind    string `json:"kind"`
	AtMS    *int64 `json:"atMs,omitempty"`
	EveryMS *int64 `json:"everyMs,omitempty"`
	Expr    string `json:"expr,omitempty"`
	TZ      string `json:"tz,omitempty"`
}

// Location returns the time zone in which the schedule's cron expression is
// evaluated. Only cron schedules can carry a per-job zone; every and at
// schedules use the process time zone. An empty or invalid IANA name also falls
// back to time.Local so rendering never fails, while the scheduler itself still
// rejects invalid zones when a job is created or updated.
func (schedule CronSchedule) Location() *time.Location {
	if schedule.Kind == "cron" && schedule.TZ != "" {
		if loc, err := time.LoadLocation(schedule.TZ); err == nil {
			return loc
		}
	}
	return time.Local
}

type CronPayload struct {
	Message string `json:"message"`
	Command string `json:"command,omitempty"`
	Channel string `json:"channel,omitempty"`
	To      string `json:"to,omitempty"`
}

// CronRunRecord is one past execution of a job. The scheduler keeps a small
// bounded history so the dashboard can show recent runs without parsing logs.
type CronRunRecord struct {
	RunAtMS    int64  `json:"runAtMs"`
	Status     string `json:"status"`
	Error      string `json:"error,omitempty"`
	DurationMS int64  `json:"durationMs"`
}

type CronJobState struct {
	NextRunAtMS *int64          `json:"nextRunAtMs,omitempty"`
	LastRunAtMS *int64          `json:"lastRunAtMs,omitempty"`
	LastStatus  string          `json:"lastStatus,omitempty"`
	LastError   string          `json:"lastError,omitempty"`
	RunHistory  []CronRunRecord `json:"runHistory,omitempty"`
}

type CronJob struct {
	ID             string       `json:"id"`
	Name           string       `json:"name"`
	Enabled        bool         `json:"enabled"`
	Schedule       CronSchedule `json:"schedule"`
	Payload        CronPayload  `json:"payload"`
	State          CronJobState `json:"state"`
	CreatedAtMS    int64        `json:"createdAtMs"`
	UpdatedAtMS    int64        `json:"updatedAtMs"`
	DeleteAfterRun bool         `json:"deleteAfterRun"`
}

// CronPendingDelivery is a job result that could not be delivered because the
// destination had no live connection. It is persisted in jobs.json so a
// background run is recorded as successful and the reply is delivered when the
// recipient reconnects.
type CronPendingDelivery struct {
	ID              string `json:"id"`
	JobID           string `json:"jobId,omitempty"`
	Channel         string `json:"channel"`
	To              string `json:"to"`
	Content         string `json:"content"`
	CreatedAtMS     int64  `json:"createdAtMs"`
	Attempts        int    `json:"attempts,omitempty"`
	NextAttemptAtMS int64  `json:"nextAttemptAtMs,omitempty"`
	LastError       string `json:"lastError,omitempty"`
}

type CronStore struct {
	Version           int                   `json:"version"`
	Jobs              []CronJob             `json:"jobs"`
	PendingDeliveries []CronPendingDelivery `json:"pendingDeliveries,omitempty"`
}

type JobHandler func(job *CronJob) (string, error)

// PendingDeliveryHandler attempts to deliver one queued cron result.
type PendingDeliveryHandler func(delivery CronPendingDelivery) error

const (
	// cronRunHistoryLimit caps how many past runs are retained per job.
	cronRunHistoryLimit = 10
	// defaultMaxConcurrent caps concurrent job execution by default so a
	// burst of due jobs cannot spawn an unbounded number of agent turns.
	defaultMaxConcurrent = 5
	// maxCronErrorBytes caps the handler error kept in job state. Provider
	// errors can embed whole response bodies, and the store is rewritten on
	// every run, so one failure must not grow jobs.json without bound.
	maxCronErrorBytes = 1024
	// cronErrorTruncatedSuffix marks an error shortened to maxCronErrorBytes.
	cronErrorTruncatedSuffix = "… [truncated]"
	// cronPendingDeliveryLimit bounds the persisted outbox so repeated runs
	// while a channel stays offline cannot grow jobs.json without bound.
	cronPendingDeliveryLimit = 64
	cronPendingRetryInitial  = time.Second
	cronPendingRetryMax      = time.Minute
)

var (
	ErrJobRunning        = errors.New("job is already running")
	ErrJobNotFound       = errors.New("job not found")
	ErrServiceNotRunning = errors.New("cron service is not running")
	ErrNoJobHandler      = errors.New("no job handler configured")
	ErrServiceBusy       = errors.New("cron service is busy")
)

type CronService struct {
	storePath string
	store     *CronStore
	onJob     JobHandler
	mu        sync.RWMutex
	running   bool
	stopChan  chan struct{}
	wakeChan  chan struct{}
	gronx     *gronx.Gronx
	// reloadEvery is the polling interval used to detect external edits of the
	// store file (hand edits, CLI). Zero disables hot-reload.
	reloadEvery time.Duration
	// storeStat is the state of the store file as last read or written by this
	// service; any difference means someone else changed it.
	storeStat os.FileInfo
	// recoveryNotice describes the last automatic recovery from an invalid
	// store file, or is empty when no recovery happened.
	recoveryNotice string
	// inFlight holds the IDs of jobs whose handler is executing, guarded by mu.
	// A job is claimed under mu before its goroutine starts and released when
	// executeJobByID returns, so a job never runs concurrently with itself.
	inFlight map[string]struct{}
	// maxConcurrent caps how many jobs execute at once; a non-positive value
	// means unlimited. activeJobs counts claimed jobs holding a slot. Both are
	// guarded by mu.
	maxConcurrent int
	activeJobs    int
	// pendingHandler delivers queued results when their recipient is reachable.
	// pendingRunning prevents overlapping retry passes. Guarded by mu.
	pendingHandler PendingDeliveryHandler
	pendingRunning bool
}

func NewCronService(storePath string, onJob JobHandler) *CronService {
	cs := &CronService{
		storePath:     storePath,
		onJob:         onJob,
		gronx:         gronx.New(),
		wakeChan:      make(chan struct{}, 1),
		inFlight:      make(map[string]struct{}),
		maxConcurrent: defaultMaxConcurrent,
	}
	// Initialize and load store on creation
	cs.loadStore()
	return cs
}

func (cs *CronService) Start() error {
	cs.mu.Lock()
	defer cs.mu.Unlock()

	if cs.running {
		return nil
	}

	if err := cs.loadStore(); err != nil {
		return fmt.Errorf("failed to load store: %w", err)
	}

	cs.recomputeNextRuns()
	if err := cs.saveStoreUnsafe(); err != nil {
		return fmt.Errorf("failed to save store: %w", err)
	}

	cs.stopChan = make(chan struct{})
	if cs.wakeChan == nil {
		// Buffered so a notify() that races with the loop recomputing its
		// wake time is not lost.
		cs.wakeChan = make(chan struct{}, 1)
	}
	cs.running = true
	go cs.runLoop(cs.stopChan)

	return nil
}

func (cs *CronService) Stop() {
	cs.mu.Lock()
	defer cs.mu.Unlock()

	if !cs.running {
		return
	}

	cs.running = false
	if cs.stopChan != nil {
		close(cs.stopChan)
		cs.stopChan = nil
	}
}

func (cs *CronService) runLoop(stopChan chan struct{}) {
	timer := time.NewTimer(time.Hour)
	if !timer.Stop() {
		<-timer.C
	}
	defer timer.Stop()

	var reloadC <-chan time.Time
	cs.mu.RLock()
	reloadEvery := cs.reloadEvery
	cs.mu.RUnlock()
	if reloadEvery > 0 {
		reloadTicker := time.NewTicker(reloadEvery)
		defer reloadTicker.Stop()
		reloadC = reloadTicker.C
	}

	for {
		// every loop, recalculate the next wake time
		cs.mu.RLock()
		nextWake := cs.getNextWakeMS()
		handlerAvailable := cs.onJob != nil
		pendingWake, pendingAvailable := cs.getNextPendingWakeMS()
		cs.mu.RUnlock()

		var wake *int64
		if handlerAvailable && nextWake != nil {
			wake = nextWake
		}
		if pendingAvailable && (wake == nil || pendingWake < *wake) {
			pendingCopy := pendingWake
			wake = &pendingCopy
		}

		var delay time.Duration
		now := time.Now().UnixMilli()

		if wake == nil {
			// No jobs, or no handler to run them: sleep for a long time (or
			// until a job or handler is installed). Staying idle instead of
			// waking on a due time that cannot be consumed also avoids a hot
			// loop when occurrences pile up while the handler is missing.
			delay = time.Hour
		} else {
			diff := *wake - now
			if diff <= 0 {
				delay = 0
			} else {
				delay = time.Duration(diff) * time.Millisecond
			}
		}

		timer.Reset(delay)

		select {
		case <-stopChan:
			return
		case <-cs.wakeChan: // wake on new job or update
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			continue
		case <-reloadC:
			// The loop recomputes its wake time on the next iteration, so no notify is needed.
			cs.mu.Lock()
			if cs.running {
				cs.syncFromDiskUnsafe()
			}
			cs.mu.Unlock()
		case <-timer.C:
			cs.checkJobs()
			cs.retryPendingDeliveries()
		}
	}
}

func (cs *CronService) checkJobs() {
	cs.mu.Lock()

	if !cs.running {
		cs.mu.Unlock()
		return
	}

	// Without a handler a due occurrence cannot be executed. Leave the
	// schedule untouched instead of advancing it (and finalizing one-time
	// jobs) so disabling the cron tool does not silently consume reminders.
	if cs.onJob == nil {
		cs.mu.Unlock()
		return
	}

	cs.syncFromDiskUnsafe()

	now := time.Now().UnixMilli()
	var dueJobIDs []string

	// Collect jobs that are due (we need to copy them to execute outside lock)
	for i := range cs.store.Jobs {
		job := &cs.store.Jobs[i]
		if job.Enabled && job.State.NextRunAtMS != nil && *job.State.NextRunAtMS <= now {
			dueJobIDs = append(dueJobIDs, job.ID)
		}
	}

	// Claim each due job and reserve an execution slot under the same lock.
	// Whoever claims first runs the job, the other side backs off. A job that
	// cannot get a slot is recorded as skipped and its occurrence is consumed
	// instead of being queued: on small hosts, accumulating agent turns is
	// worse than dropping one occurrence.
	runnable := dueJobIDs[:0]
	skippedBusy := make(map[string]struct{})
	for _, jobID := range dueJobIDs {
		if !cs.claimJobUnsafe(jobID) {
			job, _ := cs.getJobUnsafe(jobID)
			name := jobID
			if job != nil {
				name = job.Name
			}
			log.Printf("[cron] job '%s' (id: %s) is still running, skipping scheduled run", name, jobID)
			continue
		}
		if !cs.tryAcquireSlotUnsafe() {
			delete(cs.inFlight, jobID)
			skippedBusy[jobID] = struct{}{}
			continue
		}
		runnable = append(runnable, jobID)
	}

	// Advance the schedule for due jobs synchronously before unlocking. This
	// keeps the scheduler loop's wake time valid while the handler runs in a
	// goroutine, and prevents duplicate execution. Occurrences dropped for
	// capacity are recorded as skipped; one-time jobs are finalized.
	var drop map[string]struct{}
	for i := range cs.store.Jobs {
		job := &cs.store.Jobs[i]
		if job.State.NextRunAtMS == nil || *job.State.NextRunAtMS > now {
			continue
		}
		cs.advanceNextRun(job, now)
		if _, busy := skippedBusy[job.ID]; !busy {
			continue
		}
		if cs.markJobSkippedBusy(job, now) {
			if drop == nil {
				drop = make(map[string]struct{})
			}
			drop[job.ID] = struct{}{}
		}
	}
	if len(drop) > 0 {
		kept := cs.store.Jobs[:0]
		for _, job := range cs.store.Jobs {
			if _, ok := drop[job.ID]; ok {
				continue
			}
			kept = append(kept, job)
		}
		cs.store.Jobs = kept
	}
	if len(skippedBusy) > 0 {
		log.Printf(
			"[cron] concurrency limit reached (%d), skipped %d due job(s)",
			cs.maxConcurrent, len(skippedBusy),
		)
	}

	if err := cs.saveStoreUnsafe(); err != nil {
		log.Printf("[cron] failed to save store: %v", err)
	}

	cs.mu.Unlock()

	// Execute jobs outside the lock, each in its own goroutine so a slow
	// handler does not block the scheduler loop or other due jobs.
	for _, jobID := range runnable {
		go cs.executeClaimedJob(jobID)
	}
}

// tryAcquireSlotUnsafe reserves an execution slot and reports whether one was
// available. A non-positive maxConcurrent means unlimited. Callers hold cs.mu.
func (cs *CronService) tryAcquireSlotUnsafe() bool {
	if cs.maxConcurrent > 0 && cs.activeJobs >= cs.maxConcurrent {
		return false
	}
	cs.activeJobs++
	return true
}

// releaseSlotUnsafe frees an execution slot. Callers hold cs.mu.
func (cs *CronService) releaseSlotUnsafe() {
	if cs.activeJobs > 0 {
		cs.activeJobs--
	}
}

// markJobSkippedBusy records an occurrence dropped because every execution
// slot was busy. It reports whether a one-time job must be removed from the
// store, mirroring executeJobByID's finalization.
func (cs *CronService) markJobSkippedBusy(job *CronJob, nowMS int64) (drop bool) {
	reason := fmt.Sprintf("busy: concurrency limit %d reached", cs.maxConcurrent)
	job.State.LastRunAtMS = &nowMS
	job.State.LastStatus = "skipped"
	job.State.LastError = reason
	job.UpdatedAtMS = nowMS
	appendCronRun(job, CronRunRecord{
		RunAtMS: nowMS,
		Status:  "skipped",
		Error:   reason,
	})

	if job.Schedule.Kind != "at" {
		return false
	}
	if job.DeleteAfterRun {
		return true
	}
	job.Enabled = false
	job.State.NextRunAtMS = nil
	return false
}

// getJobUnsafe returns a copy of jobID. Callers hold cs.mu.
func (cs *CronService) getJobUnsafe(jobID string) (*CronJob, bool) {
	for i := range cs.store.Jobs {
		if cs.store.Jobs[i].ID == jobID {
			job := cloneCronJob(cs.store.Jobs[i])
			return &job, true
		}
	}
	return nil, false
}

// claimJobUnsafe marks jobID as executing and reports false if it already is.
// The caller must hold cs.mu and must pair a successful claim with an
// execution slot and executeJobByID, which releases both.
func (cs *CronService) claimJobUnsafe(jobID string) bool {
	if _, busy := cs.inFlight[jobID]; busy {
		return false
	}
	cs.inFlight[jobID] = struct{}{}
	return true
}

// releaseExecution clears the job's in-flight marker and frees its execution
// slot. Called when executeJobByID returns.
func (cs *CronService) releaseExecution(jobID string) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	delete(cs.inFlight, jobID)
	cs.releaseSlotUnsafe()
}

// executeClaimedJob runs a job already claimed via claimJobUnsafe, containing
// any panic so it cannot take down the process.
func (cs *CronService) executeClaimedJob(jobID string) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[cron] recovered panic while executing job %s: %v", jobID, r)
		}
	}()
	cs.executeJobByID(jobID)
}

// RunJob starts a job immediately, regardless of its schedule or enabled state,
// and returns without waiting for the handler. The schedule is left untouched,
// except that one-time jobs are finalized as after any other run. It returns
// ErrJobRunning if the job is already executing (scheduled or manual) and
// ErrServiceBusy when every execution slot is occupied.
func (cs *CronService) RunJob(jobID string) error {
	cs.mu.Lock()
	defer cs.mu.Unlock()

	if !cs.running {
		return ErrServiceNotRunning
	}
	if cs.onJob == nil {
		// Executing without a handler would consume a one-time job and record
		// it as skipped. Reject it so the occurrence stays scheduled.
		return ErrNoJobHandler
	}
	found := false
	for i := range cs.store.Jobs {
		if cs.store.Jobs[i].ID == jobID {
			found = true
			break
		}
	}
	if !found {
		return ErrJobNotFound
	}
	if !cs.claimJobUnsafe(jobID) {
		return ErrJobRunning
	}
	if !cs.tryAcquireSlotUnsafe() {
		delete(cs.inFlight, jobID)
		return fmt.Errorf("%w: concurrency limit %d reached", ErrServiceBusy, cs.maxConcurrent)
	}

	go cs.executeClaimedJob(jobID)
	return nil
}

func (cs *CronService) executeJobByID(jobID string) {
	defer cs.releaseExecution(jobID)

	startTime := time.Now().UnixMilli()

	cs.mu.RLock()
	var callbackJob *CronJob
	onJob := cs.onJob
	for i := range cs.store.Jobs {
		job := &cs.store.Jobs[i]
		if job.ID == jobID {
			jobCopy := *job
			callbackJob = &jobCopy
			break
		}
	}
	cs.mu.RUnlock()

	if callbackJob == nil {
		log.Printf("[cron] job %s not found, skipping", jobID)
		return
	}

	// Log job execution start
	log.Printf("[cron] ▶ executing job '%s' (id: %s, schedule: %s, channel: %s)",
		callbackJob.Name, jobID, callbackJob.Schedule.Kind, callbackJob.Payload.Channel)

	var (
		err     error
		skipped bool
	)
	if onJob != nil {
		// Isolate handler panics so the job state is still updated and the
		// schedule remains alive instead of being left with a nil next run.
		func() {
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("job handler panicked: %v", r)
				}
			}()
			_, err = onJob(callbackJob)
		}()
	} else {
		skipped = true
	}

	execDuration := time.Now().UnixMilli() - startTime

	// Now acquire lock to update state
	cs.mu.Lock()
	defer cs.mu.Unlock()

	cs.syncFromDiskUnsafe()

	var job *CronJob
	for i := range cs.store.Jobs {
		if cs.store.Jobs[i].ID == jobID {
			job = &cs.store.Jobs[i]
			break
		}
	}
	if job == nil {
		log.Printf("[cron] job %s disappeared before state update", jobID)
		return
	}

	job.State.LastRunAtMS = &startTime
	job.UpdatedAtMS = time.Now().UnixMilli()

	switch {
	case err != nil:
		job.State.LastStatus = "error"
		job.State.LastError = sanitizeCronError(err)
		log.Printf("[cron] ✗ job '%s' failed after %dms: %s", job.Name, execDuration, job.State.LastError)
	case skipped:
		job.State.LastStatus = "skipped"
		job.State.LastError = "no job handler configured"
	default:
		job.State.LastStatus = "ok"
		job.State.LastError = ""
	}

	appendCronRun(job, CronRunRecord{
		RunAtMS:    startTime,
		Status:     job.State.LastStatus,
		Error:      job.State.LastError,
		DurationMS: execDuration,
	})

	// Recurring schedules were already advanced in checkJobs; only one-time
	// jobs need their lifecycle finalized here.
	var nextRunStr string
	if job.Schedule.Kind == "at" {
		if job.DeleteAfterRun {
			cs.removeJobUnsafe(job.ID)
			nextRunStr = "(deleted)"
		} else {
			job.Enabled = false
			job.State.NextRunAtMS = nil
			nextRunStr = "(disabled)"
		}
	} else if job.State.NextRunAtMS != nil {
		nextRunStr = time.UnixMilli(*job.State.NextRunAtMS).Format("2006-01-02 15:04:05")
	} else {
		nextRunStr = "(none)"
	}

	switch {
	case err != nil:
		// Failure already logged above.
	case skipped:
		log.Printf(
			"[cron] ⚠ job '%s' skipped in %dms (no job handler), next run: %s",
			job.Name, execDuration, nextRunStr,
		)
	default:
		log.Printf("[cron] ✓ job '%s' completed in %dms, next run: %s", job.Name, execDuration, nextRunStr)
	}

	if err := cs.saveStoreUnsafe(); err != nil {
		log.Printf("[cron] failed to save store: %v", err)
	}
}

// advanceNextRun moves a due job to its next occurrence. Recurring jobs are
// anchored to their previously scheduled time so handler duration and loop
// wake lateness do not accumulate drift. If the scheduled time is so far in
// the past that the next occurrence already elapsed (e.g. after downtime), it
// re-anchors to now to avoid a catch-up burst.
func (cs *CronService) advanceNextRun(job *CronJob, nowMS int64) {
	if job.Schedule.Kind == "at" {
		// One-time jobs are finalized by executeJobByID.
		job.State.NextRunAtMS = nil
		return
	}

	anchor := nowMS
	if job.State.NextRunAtMS != nil {
		anchor = *job.State.NextRunAtMS
	}

	next := cs.computeNextRun(&job.Schedule, anchor)
	if next != nil && *next <= nowMS {
		next = cs.computeNextRun(&job.Schedule, nowMS)
	}
	job.State.NextRunAtMS = next
}

func (cs *CronService) computeNextRun(schedule *CronSchedule, nowMS int64) *int64 {
	switch schedule.Kind {
	case "at":
		if schedule.AtMS != nil && *schedule.AtMS > nowMS {
			return schedule.AtMS
		}
		return nil
	case "every":
		if schedule.EveryMS == nil || *schedule.EveryMS <= 0 {
			return nil
		}
		next := nowMS + *schedule.EveryMS
		return &next
	case "cron":
		if schedule.Expr == "" {
			return nil
		}

		// Use gronx to calculate next run time, honoring the schedule timezone
		// when provided. gronx computes in the location of the reference time,
		// so evaluate in the target location and return an absolute instant.
		now := time.UnixMilli(nowMS)
		if schedule.TZ != "" {
			loc, err := time.LoadLocation(schedule.TZ)
			if err != nil {
				log.Printf(
					"[cron] invalid timezone '%s' for expr '%s': %v",
					schedule.TZ, schedule.Expr, err,
				)
				return nil
			}
			now = now.In(loc)
		}

		nextTime, err := gronx.NextTickAfter(schedule.Expr, now, false)
		if err != nil {
			log.Printf("[cron] failed to compute next run for expr '%s': %v", schedule.Expr, err)
			return nil
		}

		nextMS := nextTime.UnixMilli()
		return &nextMS
	default:
		log.Printf("[cron] unknown schedule kind '%s'", schedule.Kind)
		return nil
	}
}

// wake up the loop to re-evaluate next wake time immediately (e.g. after add/update/remove jobs)
func (cs *CronService) notify() {
	select {
	case cs.wakeChan <- struct{}{}:
	default:
		// if the channel is full, it means the loop will wake up soon anyway, so we can skip sending
	}
}

func (cs *CronService) recomputeNextRuns() {
	now := time.Now().UnixMilli()
	kept := cs.store.Jobs[:0]
	for i := range cs.store.Jobs {
		job := &cs.store.Jobs[i]

		if job.Enabled && job.Schedule.Kind == "at" &&
			(job.Schedule.AtMS == nil || *job.Schedule.AtMS <= now) {
			// The one-time schedule elapsed while the service was down; it can
			// never fire again. Finalize it instead of leaving an enabled job
			// with a nil next run that the scheduler will ignore forever.
			if job.DeleteAfterRun {
				log.Printf(
					"[cron] dropping one-time job '%s' (id: %s) whose scheduled time elapsed before startup",
					job.Name, job.ID,
				)
				continue
			}
			job.Enabled = false
			job.State.NextRunAtMS = nil
			kept = append(kept, *job)
			continue
		}

		if job.Enabled {
			job.State.NextRunAtMS = cs.computeNextRun(&job.Schedule, now)
		}
		kept = append(kept, *job)
	}
	cs.store.Jobs = kept
}

func (cs *CronService) getNextWakeMS() *int64 {
	var nextWake *int64
	for _, job := range cs.store.Jobs {
		if job.Enabled && job.State.NextRunAtMS != nil {
			if nextWake == nil || *job.State.NextRunAtMS < *nextWake {
				nextWake = job.State.NextRunAtMS
			}
		}
	}
	return nextWake
}

// getNextPendingWakeMS returns the earliest pending delivery attempt time.
// Callers hold cs.mu (read or write).
func (cs *CronService) getNextPendingWakeMS() (int64, bool) {
	if cs.pendingHandler == nil || len(cs.store.PendingDeliveries) == 0 {
		return 0, false
	}
	var next int64
	for _, delivery := range cs.store.PendingDeliveries {
		if delivery.NextAttemptAtMS == 0 {
			return 0, true
		}
		if next == 0 || delivery.NextAttemptAtMS < next {
			next = delivery.NextAttemptAtMS
		}
	}
	return next, true
}

// SetPendingDeliveryHandler installs the callback used to retry persisted
// pending deliveries. Passing nil disables retries.
func (cs *CronService) SetPendingDeliveryHandler(handler PendingDeliveryHandler) {
	cs.mu.Lock()
	cs.pendingHandler = handler
	cs.mu.Unlock()
	cs.notify()
}

// QueuePendingDelivery persists a job result for later delivery when the
// destination channel is temporarily unavailable.
func (cs *CronService) QueuePendingDelivery(
	jobID, channel, to, content string,
) (CronPendingDelivery, error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()

	cs.syncFromDiskUnsafe()
	now := time.Now().UnixMilli()
	delivery := CronPendingDelivery{
		ID:              generateID(),
		JobID:           jobID,
		Channel:         channel,
		To:              to,
		Content:         content,
		CreatedAtMS:     now,
		NextAttemptAtMS: now + cronPendingRetryInitial.Milliseconds(),
	}
	previous := append([]CronPendingDelivery(nil), cs.store.PendingDeliveries...)
	cs.store.PendingDeliveries = append(cs.store.PendingDeliveries, delivery)
	if overflow := len(cs.store.PendingDeliveries) - cronPendingDeliveryLimit; overflow > 0 {
		cs.store.PendingDeliveries = append(
			[]CronPendingDelivery(nil),
			cs.store.PendingDeliveries[overflow:]...,
		)
		log.Printf("[cron] pending delivery queue full, dropped %d oldest result(s)", overflow)
	}
	if err := cs.saveStoreUnsafe(); err != nil {
		// Keep the queue consistent with disk when persistence fails.
		cs.store.PendingDeliveries = previous
		return CronPendingDelivery{}, err
	}
	cs.notify()
	return delivery, nil
}

// PendingDeliveries returns a copy of the persisted outbox.
func (cs *CronService) PendingDeliveries() []CronPendingDelivery {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	if len(cs.store.PendingDeliveries) == 0 {
		return nil
	}
	out := make([]CronPendingDelivery, len(cs.store.PendingDeliveries))
	copy(out, cs.store.PendingDeliveries)
	return out
}

// retryPendingDeliveries starts one pass over due queued results.
func (cs *CronService) retryPendingDeliveries() {
	now := time.Now().UnixMilli()

	cs.mu.Lock()
	if !cs.running || cs.pendingHandler == nil || cs.pendingRunning {
		cs.mu.Unlock()
		return
	}
	due := make([]CronPendingDelivery, 0, len(cs.store.PendingDeliveries))
	for _, delivery := range cs.store.PendingDeliveries {
		if delivery.NextAttemptAtMS == 0 || delivery.NextAttemptAtMS <= now {
			due = append(due, delivery)
		}
	}
	if len(due) == 0 {
		cs.mu.Unlock()
		return
	}
	cs.pendingRunning = true
	handler := cs.pendingHandler
	cs.mu.Unlock()

	go func() {
		defer func() {
			cs.mu.Lock()
			cs.pendingRunning = false
			cs.mu.Unlock()
			cs.notify()
		}()
		for _, delivery := range due {
			if err := handler(delivery); err != nil {
				cs.recordPendingDeliveryFailure(delivery.ID, err)
				continue
			}
			cs.completePendingDelivery(delivery.ID)
		}
	}()
}

func (cs *CronService) completePendingDelivery(id string) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.syncFromDiskUnsafe()

	kept := cs.store.PendingDeliveries[:0]
	var delivered *CronPendingDelivery
	for i := range cs.store.PendingDeliveries {
		delivery := cs.store.PendingDeliveries[i]
		if delivery.ID == id {
			copyDelivery := delivery
			delivered = &copyDelivery
			continue
		}
		kept = append(kept, delivery)
	}
	cs.store.PendingDeliveries = kept
	if delivered == nil {
		return
	}
	log.Printf(
		"[cron] ✓ delivered queued result for job %s to %s:%s",
		delivered.JobID, delivered.Channel, delivered.To,
	)
	if err := cs.saveStoreUnsafe(); err != nil {
		log.Printf("[cron] failed to save store after pending delivery: %v", err)
	}
}

func (cs *CronService) recordPendingDeliveryFailure(id string, cause error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.syncFromDiskUnsafe()

	for i := range cs.store.PendingDeliveries {
		delivery := &cs.store.PendingDeliveries[i]
		if delivery.ID != id {
			continue
		}
		delivery.Attempts++
		delivery.LastError = sanitizeCronError(cause)
		delivery.NextAttemptAtMS = time.Now().UnixMilli() + pendingRetryBackoff(delivery.Attempts).Milliseconds()
		if err := cs.saveStoreUnsafe(); err != nil {
			log.Printf("[cron] failed to save pending delivery failure: %v", err)
		}
		return
	}
}

func pendingRetryBackoff(attempts int) time.Duration {
	delay := cronPendingRetryInitial
	for i := 1; i < attempts; i++ {
		delay *= 2
		if delay >= cronPendingRetryMax {
			return cronPendingRetryMax
		}
	}
	if delay > cronPendingRetryMax {
		return cronPendingRetryMax
	}
	return delay
}

func (cs *CronService) Load() error {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return cs.loadStore()
}

func (cs *CronService) SetOnJob(handler JobHandler) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.onJob = handler
	// Wake the scheduler: it idles while no handler is installed, so a job
	// that became due in the meantime must be picked up immediately.
	cs.notify()
}

func newEmptyStore() *CronStore {
	return &CronStore{Version: 1, Jobs: []CronJob{}}
}

// storeBackupSuffix names the copy of the last good store next to the primary
// file, used to recover when the primary file was corrupted.
const storeBackupSuffix = ".bak"

// errStoreParse marks a store file that was read but is not valid JSON. Read
// errors keep their original identity and are not treated as corruption.
var errStoreParse = errors.New("cron store is not valid JSON")

func readStoreFile(path string) (*CronStore, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	store := newEmptyStore()
	if err := json.Unmarshal(data, store); err != nil {
		return nil, fmt.Errorf("%w: %w", errStoreParse, err)
	}
	return store, nil
}

// loadStore replaces the in-memory store with the file content. On first load a
// missing file yields an empty store; afterwards a missing file keeps the
// current store. A corrupt file is moved aside and the last good backup is
// loaded instead, so a bad jobs.json cannot keep the gateway from starting.
func (cs *CronService) loadStore() error {
	// Stat before reading: a write landing in between is then seen as a change.
	cs.storeStat, _ = os.Stat(cs.storePath)

	store, err := readStoreFile(cs.storePath)
	switch {
	case err == nil:
		sanitizeStoreErrors(store)
		cs.store = store
	case os.IsNotExist(err):
		// Start reloads right after construction: keep a store recovered in the
		// meantime instead of wiping it because the corrupt file is gone.
		if cs.store == nil {
			cs.store = newEmptyStore()
		}
	case errors.Is(err, errStoreParse):
		cs.recoverCorruptStore(err)
	default:
		if cs.store == nil {
			cs.store = newEmptyStore()
		}
		return err
	}
	return nil
}

// recoverCorruptStore preserves an unreadable store for inspection and loads
// the last good backup, or an empty store when no usable backup exists.
func (cs *CronService) recoverCorruptStore(cause error) {
	quarantine := fmt.Sprintf("%s.corrupt-%s", cs.storePath, time.Now().Format("20060102-150405.000000000"))
	location := fmt.Sprintf("moved to %s", quarantine)
	if err := os.Rename(cs.storePath, quarantine); err != nil {
		location = fmt.Sprintf("left in place (%v)", err)
		log.Printf("[cron] store %s is invalid (%v) and could not be moved aside: %v", cs.storePath, cause, err)
	} else {
		log.Printf("[cron] store %s is invalid (%v); moved it to %s", cs.storePath, cause, quarantine)
	}

	backupPath := cs.storePath + storeBackupSuffix
	backup, err := readStoreFile(backupPath)
	switch {
	case err == nil:
		sanitizeStoreErrors(backup)
		cs.store = backup
		cs.recoveryNotice = fmt.Sprintf(
			"cron store was invalid and %s; restored %d jobs from %s",
			location, len(backup.Jobs), backupPath,
		)
		log.Printf("[cron] restored %d jobs from %s", len(backup.Jobs), backupPath)
	case os.IsNotExist(err):
		cs.store = newEmptyStore()
		cs.recoveryNotice = fmt.Sprintf(
			"cron store was invalid and %s; no backup found, starting with no jobs",
			location,
		)
		log.Printf("[cron] no backup at %s; starting with an empty store", backupPath)
	default:
		cs.store = newEmptyStore()
		cs.recoveryNotice = fmt.Sprintf(
			"cron store was invalid and %s; backup %s is unusable (%v), starting with no jobs",
			location, backupPath, err,
		)
		log.Printf("[cron] backup %s is unusable (%v); starting with an empty store", backupPath, err)
	}
}

// StoreRecoveryNotice describes the last automatic recovery from an invalid
// store file, or returns an empty string when no recovery happened.
func (cs *CronService) StoreRecoveryNotice() string {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	return cs.recoveryNotice
}

func (cs *CronService) saveStoreUnsafe() error {
	data, err := json.MarshalIndent(cs.store, "", "  ")
	if err != nil {
		return err
	}

	// Use unified atomic write utility with explicit sync for flash storage reliability.
	if err := fileutil.WriteFileAtomic(cs.storePath, data, 0o600); err != nil {
		return err
	}
	// Our own write must not look like an external edit.
	cs.storeStat, _ = os.Stat(cs.storePath)

	// Keep a copy of the last good store so a corrupted primary file can be
	// recovered on the next start. The primary write already succeeded, so a
	// backup failure only weakens recovery and must not fail the save.
	if err := fileutil.WriteFileAtomic(cs.storePath+storeBackupSuffix, data, 0o600); err != nil {
		log.Printf("[cron] failed to update store backup %s: %v", cs.storePath+storeBackupSuffix, err)
	}
	return nil
}

// SetMaxConcurrent caps how many jobs may execute at the same time. A
// non-positive value removes the cap. It is safe to call while the service is
// running; the new limit applies to jobs dispatched after the call.
func (cs *CronService) SetMaxConcurrent(n int) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.maxConcurrent = n
}

// SetReloadInterval sets how often the store file is polled for external edits
// (hand edits, CLI). A non-positive value disables hot-reload. Call before Start.
func (cs *CronService) SetReloadInterval(d time.Duration) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.reloadEvery = d
}

// storeChanged reports whether the store file differs from what this service
// last read or wrote. A missing or unreadable file is not a change: the
// in-memory store stays authoritative and the next save recreates the file.
// ponytail: mtime+size only; a same-size edit within the filesystem timestamp
// granularity of our own write is missed. Hash the content if that ever matters.
func (cs *CronService) storeChanged() (os.FileInfo, bool) {
	info, err := os.Stat(cs.storePath)
	if err != nil {
		return nil, false
	}
	prev := cs.storeStat
	return info, prev == nil || info.Size() != prev.Size() || !info.ModTime().Equal(prev.ModTime())
}

// syncFromDiskUnsafe replaces the in-memory store when the store file was
// changed by someone else. Callers hold cs.mu. Mutators call it before touching
// the store so an external edit is never overwritten by a stale in-memory copy;
// the poll tick in runLoop calls it to pick edits up while idle.
func (cs *CronService) syncFromDiskUnsafe() {
	if cs.reloadEvery <= 0 {
		return
	}
	info, changed := cs.storeChanged()
	if !changed {
		return
	}

	next, err := readStoreFile(cs.storePath)
	// Advance the watermark even on failure so a broken file is reported once;
	// the next edit changes mtime/size again. Using the stat taken before the
	// read means a write racing with the read is picked up on the next check.
	cs.storeStat = info
	if err != nil {
		log.Printf("[cron] hot-reload failed, keeping in-memory store: %v", err)
		return
	}

	cs.replaceStoreUnsafe(next)
	if err := cs.saveStoreUnsafe(); err != nil {
		log.Printf("[cron] hot-reload: failed to persist reloaded store: %v", err)
	}
	log.Printf("[cron] store reloaded from disk (%d jobs)", len(cs.store.Jobs))
}

// replaceStoreUnsafe swaps in a store read from disk. Next runs are recomputed
// like on startup, except for jobs whose schedule and enabled flag are
// unchanged: those keep their in-memory position so unrelated edits do not
// push back (or re-anchor) a recurring job.
func (cs *CronService) replaceStoreUnsafe(next *CronStore) {
	prev := make(map[string]CronJob, len(cs.store.Jobs))
	for _, job := range cs.store.Jobs {
		prev[job.ID] = job
	}

	sanitizeStoreErrors(next)
	cs.store = next
	cs.recomputeNextRuns()

	for i := range cs.store.Jobs {
		job := &cs.store.Jobs[i]
		p, ok := prev[job.ID]
		if ok && job.Enabled && p.Enabled && p.State.NextRunAtMS != nil &&
			sameSchedule(p.Schedule, job.Schedule) {
			nextRun := *p.State.NextRunAtMS
			job.State.NextRunAtMS = &nextRun
		}
	}
}

// validateCronSchedule rejects schedules that cannot produce a next run.
func validateCronSchedule(schedule CronSchedule) error {
	switch schedule.Kind {
	case "at":
		if schedule.AtMS == nil {
			return errors.New("at schedule requires atMs")
		}
	case "every":
		if schedule.EveryMS == nil || *schedule.EveryMS <= 0 {
			return errors.New("every schedule requires a positive everyMs")
		}
	case "cron":
		expr := strings.TrimSpace(schedule.Expr)
		if expr == "" {
			return errors.New("cron schedule requires an expression")
		}
		if !gronx.IsValid(expr) {
			return fmt.Errorf("invalid cron expression %q", schedule.Expr)
		}
		if schedule.TZ != "" {
			if _, err := time.LoadLocation(schedule.TZ); err != nil {
				return fmt.Errorf("invalid timezone %q: %w", schedule.TZ, err)
			}
		}
	default:
		return fmt.Errorf("unknown schedule kind %q", schedule.Kind)
	}
	return nil
}

// validateFutureSchedule rejects schedules that cannot produce a next run now,
// including one-time schedules whose instant already elapsed. Storing such a
// job would leave it enabled with a nil next run, so it could never fire.
func validateFutureSchedule(schedule CronSchedule, nowMS int64) error {
	if err := validateCronSchedule(schedule); err != nil {
		return err
	}
	if schedule.Kind == "at" && *schedule.AtMS <= nowMS {
		return fmt.Errorf("at schedule %s is in the past", time.UnixMilli(*schedule.AtMS).Format(time.RFC3339))
	}
	return nil
}

func (cs *CronService) AddJob(
	name string,
	schedule CronSchedule,
	message string,
	channel, to string,
) (*CronJob, error) {
	if err := validateFutureSchedule(schedule, time.Now().UnixMilli()); err != nil {
		return nil, err
	}

	cs.mu.Lock()
	defer cs.mu.Unlock()

	cs.syncFromDiskUnsafe()

	now := time.Now().UnixMilli()

	// One-time tasks (at) should be deleted after execution
	deleteAfterRun := (schedule.Kind == "at")

	job := CronJob{
		ID:       generateID(),
		Name:     name,
		Enabled:  true,
		Schedule: schedule,
		Payload: CronPayload{
			Message: message,
			Channel: channel,
			To:      to,
		},
		State: CronJobState{
			NextRunAtMS: cs.computeNextRun(&schedule, now),
		},
		CreatedAtMS:    now,
		UpdatedAtMS:    now,
		DeleteAfterRun: deleteAfterRun,
	}

	cs.store.Jobs = append(cs.store.Jobs, job)
	if err := cs.saveStoreUnsafe(); err != nil {
		return nil, err
	}

	cs.notify()

	return &job, nil
}

func (cs *CronService) GetJob(jobID string) (*CronJob, bool) {
	cs.mu.RLock()
	defer cs.mu.RUnlock()

	for i := range cs.store.Jobs {
		if cs.store.Jobs[i].ID == jobID {
			jobCopy := cloneCronJob(cs.store.Jobs[i])
			return &jobCopy, true
		}
	}
	return nil, false
}

func (cs *CronService) UpdateJob(job *CronJob) error {
	cs.mu.Lock()
	defer cs.mu.Unlock()

	cs.syncFromDiskUnsafe()

	for i := range cs.store.Jobs {
		if cs.store.Jobs[i].ID == job.ID {
			now := time.Now().UnixMilli()
			if err := validateFutureSchedule(job.Schedule, now); err != nil {
				return fmt.Errorf("invalid schedule: %w", err)
			}

			previous := cs.store.Jobs[i]
			updated := cloneCronJob(*job)
			if len(updated.State.RunHistory) == 0 && len(previous.State.RunHistory) > 0 {
				updated.State.RunHistory = append([]CronRunRecord(nil), previous.State.RunHistory...)
			}
			updated.UpdatedAtMS = now
			if updated.Enabled {
				next := cs.computeNextRun(&updated.Schedule, now)
				if next == nil {
					return fmt.Errorf("schedule cannot produce a next run")
				}
				// Preserve the current next run on payload-only updates, but heal
				// an enabled job that somehow has none.
				if previous.Enabled != updated.Enabled ||
					!sameSchedule(previous.Schedule, updated.Schedule) ||
					updated.State.NextRunAtMS == nil {
					updated.State.NextRunAtMS = next
				}
			} else {
				updated.State.NextRunAtMS = nil
			}
			cs.store.Jobs[i] = updated

			cs.notify()

			return cs.saveStoreUnsafe()
		}
	}
	return ErrJobNotFound
}

func cloneCronJob(job CronJob) CronJob {
	clone := job
	if job.Schedule.AtMS != nil {
		atMS := *job.Schedule.AtMS
		clone.Schedule.AtMS = &atMS
	}
	if job.Schedule.EveryMS != nil {
		everyMS := *job.Schedule.EveryMS
		clone.Schedule.EveryMS = &everyMS
	}
	if job.State.NextRunAtMS != nil {
		nextRunAtMS := *job.State.NextRunAtMS
		clone.State.NextRunAtMS = &nextRunAtMS
	}
	if job.State.LastRunAtMS != nil {
		lastRunAtMS := *job.State.LastRunAtMS
		clone.State.LastRunAtMS = &lastRunAtMS
	}
	if len(job.State.RunHistory) > 0 {
		clone.State.RunHistory = append([]CronRunRecord(nil), job.State.RunHistory...)
	}
	return clone
}

// appendCronRun prepends a run record and keeps the newest entries bounded.
func appendCronRun(job *CronJob, record CronRunRecord) {
	history := make([]CronRunRecord, 0, min(len(job.State.RunHistory)+1, cronRunHistoryLimit))
	history = append(history, record)
	for _, previous := range job.State.RunHistory {
		if len(history) >= cronRunHistoryLimit {
			break
		}
		history = append(history, previous)
	}
	job.State.RunHistory = history
}

// sanitizeCronError bounds and masks a handler error before it is persisted in
// job state and logged. Errors are machine text and can echo request URLs,
// headers, or provider response bodies containing credentials, so they go
// through the shared redaction layer before jobs.json, the cron tool and the
// Web UI read them back.
func sanitizeCronError(err error) string {
	if err == nil {
		return ""
	}
	return sanitizeCronErrorText(err.Error())
}

// sanitizeCronErrorText is sanitizeCronError for text already extracted from
// an error, such as the values loaded from an older store.
func sanitizeCronErrorText(text string) string {
	if text == "" {
		return ""
	}
	truncated := len(text) > maxCronErrorBytes
	if truncated {
		text = truncateCronError(text)
	}
	text = redact.Text(text)
	if truncated {
		// Redaction can lengthen the text when it masks a short value.
		text = textutil.TruncateBytes(text, maxCronErrorBytes-len(cronErrorTruncatedSuffix))
		return text + cronErrorTruncatedSuffix
	}
	return text
}

// truncateCronError cuts text to the store budget without leaving a fragment
// of the token that straddles the cut. Provider errors are often one long URL
// or JSON value, and redacting only complete tokens would miss the fragment.
func truncateCronError(text string) string {
	cut := maxCronErrorBytes - len(cronErrorTruncatedSuffix)
	for cut > 0 && isCronErrorTokenByte(text[cut-1]) {
		cut--
	}
	// Token bytes are ASCII, so the scan can stop inside a multi-byte rune.
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut]
}

// isCronErrorTokenByte reports whether b can occur inside a credential or URL
// value, so truncation backs off to a delimiter instead of cutting it.
func isCronErrorTokenByte(b byte) bool {
	switch {
	case b >= '0' && b <= '9':
		return true
	case b >= 'a' && b <= 'z':
		return true
	case b >= 'A' && b <= 'Z':
		return true
	}
	switch b {
	case '-', '_', '.', '~', '+', '/', '=', '%':
		return true
	}
	return false
}

// sanitizeStoreErrors cleans error text read from a store written before errors
// were sanitized. It is idempotent, so hot reloads can run it on every read.
func sanitizeStoreErrors(store *CronStore) {
	for i := range store.Jobs {
		state := &store.Jobs[i].State
		state.LastError = sanitizeCronErrorText(state.LastError)
		for j := range state.RunHistory {
			state.RunHistory[j].Error = sanitizeCronErrorText(state.RunHistory[j].Error)
		}
	}
	for i := range store.PendingDeliveries {
		store.PendingDeliveries[i].LastError = sanitizeCronErrorText(
			store.PendingDeliveries[i].LastError,
		)
	}
}

func sameSchedule(a, b CronSchedule) bool {
	return a.Kind == b.Kind &&
		sameInt64(a.AtMS, b.AtMS) &&
		sameInt64(a.EveryMS, b.EveryMS) &&
		a.Expr == b.Expr &&
		a.TZ == b.TZ
}

func sameInt64(a, b *int64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (cs *CronService) RemoveJob(jobID string) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()

	cs.syncFromDiskUnsafe()

	return cs.removeJobUnsafe(jobID)
}

func (cs *CronService) removeJobUnsafe(jobID string) bool {
	before := len(cs.store.Jobs)
	var jobs []CronJob
	for _, job := range cs.store.Jobs {
		if job.ID != jobID {
			jobs = append(jobs, job)
		}
	}
	cs.store.Jobs = jobs
	removed := len(cs.store.Jobs) < before

	if removed {
		if err := cs.saveStoreUnsafe(); err != nil {
			log.Printf("[cron] failed to save store after remove: %v", err)
		}
	}

	cs.notify()

	return removed
}

func (cs *CronService) EnableJob(jobID string, enabled bool) (*CronJob, error) {
	cs.mu.Lock()
	defer cs.mu.Unlock()

	cs.syncFromDiskUnsafe()

	for i := range cs.store.Jobs {
		job := &cs.store.Jobs[i]
		if job.ID == jobID {
			now := time.Now().UnixMilli()
			if enabled {
				// Disabling is always safe; enabling a job whose schedule
				// cannot produce a next run would only create a zombie.
				if err := validateCronSchedule(job.Schedule); err != nil {
					return nil, fmt.Errorf("cannot enable job: %w", err)
				}
				next := cs.computeNextRun(&job.Schedule, now)
				if next == nil {
					return nil, fmt.Errorf("cannot enable job: schedule cannot produce a next run")
				}
				job.Enabled = true
				job.State.NextRunAtMS = next
			} else {
				job.Enabled = false
				job.State.NextRunAtMS = nil
			}
			job.UpdatedAtMS = now

			if err := cs.saveStoreUnsafe(); err != nil {
				log.Printf("[cron] failed to save store after enable: %v", err)
			}

			cs.notify()

			updated := cloneCronJob(*job)
			return &updated, nil
		}
	}

	return nil, ErrJobNotFound
}

func (cs *CronService) ListJobs(includeDisabled bool) []CronJob {
	cs.mu.RLock()
	defer cs.mu.RUnlock()

	jobs := make([]CronJob, 0, len(cs.store.Jobs))
	for _, job := range cs.store.Jobs {
		if !includeDisabled && !job.Enabled {
			continue
		}
		jobs = append(jobs, cloneCronJob(job))
	}
	return jobs
}

func (cs *CronService) Status() map[string]any {
	cs.mu.RLock()
	defer cs.mu.RUnlock()

	var enabledCount int
	for _, job := range cs.store.Jobs {
		if job.Enabled {
			enabledCount++
		}
	}

	return map[string]any{
		"enabled":          cs.running,
		"handlerAvailable": cs.onJob != nil,
		"jobs":             len(cs.store.Jobs),
		"nextWakeAtMS":     cs.getNextWakeMS(),
	}
}

func generateID() string {
	// Use crypto/rand for better uniqueness under concurrent access
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		// Fallback to time-based if crypto/rand fails
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}
