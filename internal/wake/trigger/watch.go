// Package trigger observes local file, condition, and script rules.
package trigger

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"sync"
	"time"

	"agent-wake/internal/wake/command"
	"agent-wake/internal/wake/store"
)

// observeCommand runs a trigger check and records its observation or error.
func observeCommand(ctx context.Context, db *store.Store, e store.Event, report func(string, error)) error {
	t := e.Config.Trigger
	var output limitedOutput
	var stdout io.Writer
	if t.Type == "script" {
		stdout = &output
	}
	err := command.Run(ctx, t.CommandConfig, e.Config.WorkDir, nil, stdout)
	if ctx.Err() != nil {
		return nil
	}
	now := time.Now()
	if t.Type == "condition" {
		var exit *exec.ExitError
		if err == nil || (errors.As(err, &exit) && exit.ExitCode() == 1) {
			return db.RecordCondition(e, now, err == nil)
		}
	} else if err == nil {
		if output.buffer.Len() == 0 {
			return nil
		}
		var id string
		var data json.RawMessage
		id, data, err = ParsePayload(output.buffer.Bytes())
		if err == nil {
			_, err := db.RegisterObserved(e, id, now, data)
			return err
		}
	}
	report("trigger check", err)
	return db.RecordTriggerError(e, now, err.Error())
}

// limitedOutput bounds the script response before it is parsed.
type limitedOutput struct {
	buffer bytes.Buffer // Captured script output up to MaxPayloadBytes.
}

func (b *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > MaxPayloadBytes-b.buffer.Len() {
		return 0, errors.New("script output exceeds 64 KiB")
	}
	return b.buffer.Write(p)
}

// triggerWatch holds transient observation state for a single rule.
type triggerWatch struct {
	revision  int64                // Rule revision used to schedule command checks.
	fileEpoch int64                // Rule epoch used by the file baseline.
	files     map[string]fileState // Observed file versions and stabilization state.
	next      time.Time            // Earliest time for the next command check.
	job       <-chan error         // Result of the current command check.
}

const maxTriggerChecks = 4

// Watch observes enabled local rules and drains command checks before returning.
// The report callback receives observation errors for diagnostic logging.
func Watch(ctx context.Context, db *store.Store, report func(string, error)) error {
	ctx, cancel := context.WithCancel(ctx)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var workers sync.WaitGroup
	defer func() {
		cancel()
		workers.Wait()
	}()
	watches := make(map[string]*triggerWatch)
	checks := 0
	for {
		events, err := db.ListTriggerEvents(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		seen := make(map[string]bool)
		for _, e := range events {
			kind := e.Config.Trigger.Type
			if e.Status != "enabled" || (kind != "file" && kind != "condition" && kind != "script") {
				continue
			}
			seen[e.ID] = true
			watch := watches[e.ID]
			if watch != nil && watch.job != nil {
				select {
				case err := <-watch.job:
					if err != nil {
						return err
					}
					watch.job = nil
					checks--
					watch.next = time.Now().Add(time.Duration(e.Config.Trigger.IntervalSeconds) * time.Second)
				default:
					continue
				}
			}
			if watch == nil || (kind != "file" && watch.revision != e.Revision) {
				watch = &triggerWatch{revision: e.Revision}
				watches[e.ID] = watch
			}
			now := time.Now()
			if kind == "file" {
				if err := watch.scanFiles(ctx, db, e, now, report); err != nil {
					return err
				}
			} else if !now.Before(watch.next) && ctx.Err() == nil && checks < maxTriggerChecks {
				done := make(chan error, 1)
				watch.job = done
				checks++
				workers.Add(1)
				go func() {
					defer workers.Done()
					done <- observeCommand(ctx, db, e, report)
				}()
			}
		}
		for id, watch := range watches {
			if !seen[id] {
				if watch.job != nil {
					select {
					case err := <-watch.job:
						if err != nil {
							return err
						}
						checks--
					default:
						continue
					}
				}
				delete(watches, id)
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}
