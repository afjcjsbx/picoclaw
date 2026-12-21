package server

import (
	"context"
	"time"

	"github.com/afjcjsbx/picoclaw/plugins/evolution/internal/evolution"
)

func nextColdPathTime(now time.Time, schedule []evolution.ColdPathTime) time.Time {
	for _, item := range schedule {
		candidate := time.Date(now.Year(), now.Month(), now.Day(), item.Hour, item.Minute, 0, 0, now.Location())
		if candidate.After(now) {
			return candidate
		}
	}
	first := schedule[0]
	tomorrow := now.AddDate(0, 0, 1)
	return time.Date(tomorrow.Year(), tomorrow.Month(), tomorrow.Day(), first.Hour, first.Minute, 0, 0, now.Location())
}

func (s *Server) stopSchedulerLocked() {
	if s.schedulerCancel != nil {
		s.schedulerCancel()
		s.schedulerCancel = nil
	}
}

func (s *Server) startSchedulerLocked(schedule []evolution.ColdPathTime) {
	if len(schedule) == 0 {
		return
	}
	s.stopSchedulerLocked()
	ctx, cancel := context.WithCancel(s.ctx)
	s.schedulerCancel = cancel
	s.workers.Add(1)
	go func() {
		defer s.workers.Done()
		now := time.Now()
		if s.opts.Now != nil {
			now = s.opts.Now()
		}
		timer := time.NewTimer(time.Until(nextColdPathTime(now, schedule)))
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if ctx.Err() != nil {
					return
				}
				s.mu.Lock()
				runner := s.runner
				s.mu.Unlock()
				if runner != nil {
					for _, workspace := range s.snapshotWorkspaces() {
						runner.Trigger(workspace)
					}
				}
				now = time.Now()
				if s.opts.Now != nil {
					now = s.opts.Now()
				}
				timer.Reset(time.Until(nextColdPathTime(now, schedule)))
			}
		}
	}()
}
