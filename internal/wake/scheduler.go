package wake

import (
	"context"
	"errors"
	"fmt"
	"time"

	"agent-wake/internal/agent"
	"agent-wake/internal/wake/config"
	"agent-wake/internal/wake/sleep"
	"agent-wake/internal/wake/store"
)

// running tracks a reserved execution until its outcome is saved.
type running struct {
	id     string             // Persisted execution identifier.
	cancel context.CancelFunc // Cancels the live Agent attempt.
	done   chan struct{}      // Closes after the final database write is attempted.
	err    error              // Final persistence error, visible after done closes.
}

func (s *service) loop(ctx context.Context, ticks <-chan time.Time, serving <-chan error, monitor sleep.Monitor, tracker *sleep.Tracker) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-serving:
			return err
		case err := <-s.fatal:
			return err
		case <-ticks:
			if ctx.Err() != nil {
				return nil
			}
			if err := s.tick(ctx, monitor.Sample, time.Now, tracker); err != nil {
				return fmt.Errorf("advance schedule: %w", err)
			}
		}
	}
}

// tick commits due schedules before dispatching work into available slots.
func (s *service) tick(ctx context.Context, sample func() sleep.Sample, wallNow func() time.Time, tracker *sleep.Tracker) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return nil
	}
	nextTracker := *tracker
	now, ready, wokeAt := nextTracker.SampleTick(sample, wallNow)
	if ready {
		if err := s.store.AdvanceDue(now, wokeAt); err != nil {
			return err
		}
	}
	*tracker = nextTracker
	if !ready {
		return nil
	}
	for len(s.active) < store.ExecutionSlots && ctx.Err() == nil {
		if err := s.dispatch(ctx, now); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			return err
		}
	}
	return nil
}

func (s *service) dispatch(ctx context.Context, now time.Time) error {
	id, err := s.store.BeginAttempt(now, s.boot)
	if err != nil {
		return err
	}
	// A durable reservation must reach the runner even if shutdown starts during this read.
	detail, err := s.store.GetExecution(context.Background(), id)
	if err != nil {
		return err
	}
	prompt, err := buildPrompt(detail)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(detail.Snapshot.TimeoutSeconds)*time.Second)
	job := &running{id: id, cancel: cancel, done: make(chan struct{})}
	s.active[id] = job
	go s.run(ctx, job, detail.Snapshot, prompt)
	return nil
}

func (s *service) run(ctx context.Context, r *running, cfg config.Config, prompt string) {
	defer r.cancel()
	out := attemptResult(s.runners.run(ctx, cfg, prompt))
	s.mu.Lock()
	defer s.mu.Unlock()
	defer close(r.done)
	r.err = s.store.FinishAttempt(r.id, time.Now(), out)
	if r.err != nil {
		// A failed final write must not free the slot or leave the service accepting new work.
		s.closing = true
		s.fatal <- fmt.Errorf("persist attempt outcome: %w", r.err)
		return
	}
	delete(s.active, r.id)
}

func attemptResult(out agent.Outcome) store.Result {
	result := store.Result{Summary: out.Summary, Artifacts: out.Artifacts, Reason: out.Reason}
	switch out.Status {
	case agent.Completed:
		result.Status = store.StatusCompleted
	case agent.Failed:
		result.Status = store.StatusFailed
	case agent.NeedsUser:
		result.Status = store.StatusNeedsUser
	case agent.Unknown:
		result.Status = store.StatusUnknown
	case agent.Canceled:
		// Only a committed stop request turns shutdown into a user cancellation.
		result.Status, result.Reason = store.StatusUnknown, "service_interrupted"
	default:
		result.Status, result.Reason = store.StatusUnknown, "unrecognized_agent_status"
	}
	return result
}

// manageExecution persists user intent before acting on a live process.
func (s *service) manageExecution(ctx context.Context, id string, resume, confirmed bool) (store.ExecutionDetail, error) {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return store.ExecutionDetail{}, &Problem{"service_unavailable", "service is shutting down"}
	}
	if r := s.active[id]; r != nil && !resume && !confirmed {
		// Persist the cancellation intent before sending a signal to our own child.
		if err := s.store.RequestStop(id); err != nil {
			s.mu.Unlock()
			return store.ExecutionDetail{}, err
		}
		r.cancel()
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return store.ExecutionDetail{}, ctx.Err()
		case <-r.done:
			if r.err != nil {
				return store.ExecutionDetail{}, r.err
			}
			return s.store.GetExecution(ctx, id)
		}
	}
	if err := s.store.ManageExecution(id, time.Now(), resume, confirmed); err != nil {
		s.mu.Unlock()
		return store.ExecutionDetail{}, err
	}
	s.mu.Unlock()
	return s.store.GetExecution(ctx, id)
}
