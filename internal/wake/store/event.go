package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"slices"
	"time"

	"agent-wake/internal/wake/config"
	"agent-wake/internal/wake/schedule"
)

// Event describes a saved rule and its current trigger state.
type Event struct {
	ID            string        `json:"event_id"`                 // Stable rule ID.
	Config        config.Config `json:"config"`                   // Saved rule configuration.
	Status        string        `json:"status"`                   // Current user-visible state.
	NextAt        *time.Time    `json:"next_at"`                  // Next scheduled occurrence.
	MissedAt      *time.Time    `json:"missed_at,omitempty"`      // Most recent missed occurrence.
	Revision      int64         `json:"revision"`                 // Version checked at trigger registration.
	MissedReason  string        `json:"missed_reason,omitempty"`  // Reason the latest occurrence was missed.
	TriggerError  string        `json:"trigger_error,omitempty"`  // Latest check error for this revision.
	TriggerStatus string        `json:"trigger_status,omitempty"` // Live subscription state, when available.
	consumed      bool          // Whether a once rule has been used.
	FileEpoch     int64         `json:"-"` // Version of the file watch baseline.
}

// CreateEvent saves a rule and captures its parent execution when requested.
func (s *Store) CreateEvent(cfg config.Config, now time.Time) (Event, error) {
	e := Event{Status: "enabled", Revision: 1}
	var next any
	at, err := schedule.Next(cfg.Trigger.At, cfg.Trigger.Cron, cfg.Trigger.Timezone, now)
	if err != nil {
		return e, &Error{"invalid_argument", err.Error()}
	}
	if !at.IsZero() {
		e.Status, e.NextAt = "scheduled", &at
		next = dbTime(at)
	}
	err = transact(s.db, func(tx *sql.Tx) error {
		if cfg.ParentExecutionID != "" {
			parent := config.ParentSnapshot{ExecutionID: cfg.ParentExecutionID}
			var outcome sql.NullString
			err := tx.QueryRow(`SELECT e.event_id,(SELECT a.result FROM attempts a WHERE a.execution_id=e.id
				AND (json_extract(a.result,'$.summary') != '' OR json_array_length(a.result,'$.artifacts') > 0)
				ORDER BY a.number DESC LIMIT 1) FROM executions e WHERE e.id=?`, parent.ExecutionID).
				Scan(&parent.EventID, &outcome)
			if err != nil {
				return err
			}
			if outcome.Valid {
				var progress Result
				if err := json.Unmarshal([]byte(outcome.String), &progress); err != nil {
					return err
				}
				parent.Summary, parent.Artifacts = progress.Summary, progress.Artifacts
			}
			cfg.Parent = &parent
		}
		e.Config = cfg
		raw, err := json.Marshal(cfg)
		if err != nil {
			return err
		}
		return tx.QueryRow(`INSERT INTO events(id,config,next_at,hook_token_hash)
			VALUES(lower(hex(randomblob(16))),?,?,?) RETURNING id`, string(raw), next, cfg.Trigger.TokenHash).Scan(&e.ID)
	})
	return e, err
}

const eventSelect = `SELECT e.id,e.config,e.next_at,e.state,e.revision,e.consumed,m.scheduled_at,
	COALESCE(m.reason,''),e.hook_token_hash,e.file_epoch,
	COALESCE((SELECT reason FROM trigger_errors WHERE event_id=e.id AND revision=e.revision ORDER BY sequence DESC LIMIT 1),'')
	FROM events e LEFT JOIN missed_schedules m ON m.event_id=e.id AND m.scheduled_at=(
		SELECT max(scheduled_at) FROM missed_schedules WHERE event_id=e.id)`

// GetEvent reads one rule and its current trigger state.
func (s *Store) GetEvent(ctx context.Context, id string) (Event, error) {
	return scanEvent(s.db.QueryRowContext(ctx, eventSelect+` WHERE e.id=?`, id))
}

// ListEvents reads rules in creation order.
func (s *Store) ListEvents(ctx context.Context) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, eventSelect+` ORDER BY e.rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Event{}
	for rows.Next() {
		item, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// ListTriggerEvents reads the enabled rules that require local observation.
func (s *Store) ListTriggerEvents(ctx context.Context) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,config,revision,file_epoch FROM events
		WHERE state='enabled' AND consumed=0
		AND json_extract(config,'$.trigger.type') IN ('file','condition','script') ORDER BY rowid`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []Event{}
	for rows.Next() {
		e := Event{Status: "enabled"}
		var raw string
		if err := rows.Scan(&e.ID, &raw, &e.Revision, &e.FileEpoch); err != nil {
			return nil, err
		}
		e.Config, err = config.ParseStored(raw)
		if err != nil {
			return nil, err
		}
		items = append(items, e)
	}
	return items, rows.Err()
}

// scanEvent derives the visible state from the saved rule and its schedule cursor.
func scanEvent(row interface{ Scan(...any) error }) (Event, error) {
	var e Event
	var rawConfig string
	var state string
	var next, missed sql.NullString
	var hash string
	err := row.Scan(&e.ID, &rawConfig, &next, &state, &e.Revision, &e.consumed, &missed, &e.MissedReason, &hash, &e.FileEpoch, &e.TriggerError)
	if err != nil {
		return e, err
	}
	e.Config, err = config.ParseStored(rawConfig)
	if err != nil {
		return e, err
	}
	e.Config.Trigger.TokenHash = hash
	e.MissedAt, err = optionalTime(missed)
	if err != nil {
		return e, err
	}
	switch {
	case state != "enabled":
		e.Status = state
	case missed.Valid && e.consumed && e.Config.Mode == "once":
		e.Status = "missed"
	case next.Valid:
		e.Status = "scheduled"
		e.NextAt, err = optionalTime(next)
	case e.consumed:
		e.Status = "consumed"
	default:
		e.Status = "enabled"
	}
	return e, err
}

// ManageEvent applies a rule change atomically and uses check, if provided, before changing a trigger or resuming a rule.
func (s *Store) ManageEvent(id, action string, raw []byte, now time.Time, check func(config.TriggerConfig) error) (Event, error) {
	var updated Event
	err := transact(s.db, func(tx *sql.Tx) error {
		e, err := scanEvent(tx.QueryRow(eventSelect+` WHERE e.id=?`, id))
		if err != nil {
			return err
		}
		conflict := func(message string) error { return &Error{"conflict", message} }
		if e.Status == "canceled" {
			return conflict("event is canceled")
		}
		switch action {
		case "update":
			cfg, err := config.Merge(raw, e.Config, true)
			if err != nil {
				return &Error{"invalid_argument", err.Error()}
			}
			encoded, err := json.Marshal(cfg)
			if err != nil {
				return err
			}
			old, next := e.Config.Trigger, cfg.Trigger
			if !reflect.DeepEqual(old, next) {
				if check != nil {
					if err := check(next); err != nil {
						return err
					}
				}
				if e.consumed {
					return conflict("once event was already consumed")
				}
				if e.Status == "paused" {
					if cfg.Mode == "once" && !e.Config.Trigger.At.IsZero() && !e.Config.Trigger.At.After(now) {
						return conflict("once event already missed while paused")
					}
					if err := missSchedules(tx, now, "paused", `id=?`, id); err != nil {
						return err
					}
				}
				at, err := schedule.Next(next.At, next.Cron, next.Timezone, now)
				if err != nil {
					return &Error{"invalid_argument", err.Error()}
				}
				if !cfg.Trigger.At.IsZero() && !at.After(now) {
					return &Error{"invalid_argument", "at must be in the future"}
				}
				resetFiles := (old.Type == "file" || next.Type == "file") &&
					(old.Type != next.Type || old.Directory != next.Directory || old.Glob != next.Glob)
				if _, err := tx.Exec(`UPDATE events SET next_at=?,hook_token_hash=?,file_epoch=file_epoch+? WHERE id=?`,
					cursorValue(at), next.TokenHash, resetFiles, id); err != nil {
					return err
				}
			}
			resetCondition := old.Type != next.Type || old.Command != next.Command || !slices.Equal(old.Args, next.Args) ||
				(next.Type == "condition" && e.Config.WorkDir != cfg.WorkDir)
			if _, err := tx.Exec(`UPDATE events SET config=?,revision=revision+1,
				condition_value=CASE WHEN ? THEN NULL ELSE condition_value END WHERE id=?`, string(encoded), resetCondition, id); err != nil {
				return err
			}
		case "pause":
			if e.Status != "scheduled" && e.Status != "enabled" {
				return conflict("only enabled events with future triggers can be paused")
			}
			if _, err := tx.Exec(`UPDATE events SET state='paused',revision=revision+1,file_epoch=file_epoch+? WHERE id=?`,
				e.Config.Trigger.Type == "file", id); err != nil {
				return err
			}
		case "resume":
			if e.Status != "paused" {
				return conflict("only paused events can be resumed")
			}
			if check != nil {
				if err := check(e.Config.Trigger); err != nil {
					return err
				}
			}
			if err := missSchedules(tx, now, "paused", `id=?`, id); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE events SET state='enabled',revision=revision+1,file_epoch=file_epoch+? WHERE id=?`,
				e.Config.Trigger.Type == "file", id); err != nil {
				return err
			}
		case "cancel":
			if err := missSchedules(tx, now, "paused", `state='paused' AND id=?`, id); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE events SET state='canceled',next_at=NULL,revision=revision+1 WHERE id=?`, id); err != nil {
				return err
			}
		}
		updated, err = scanEvent(tx.QueryRow(eventSelect+` WHERE e.id=?`, id))
		return err
	})
	return updated, err
}

// WebhookTarget reads the credential hash and rule revision used for registration.
func (s *Store) WebhookTarget(ctx context.Context, id string) (hash string, revision int64, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT hook_token_hash,revision FROM events
		WHERE id=? AND hook_token_hash!=''`, id).Scan(&hash, &revision)
	return
}
