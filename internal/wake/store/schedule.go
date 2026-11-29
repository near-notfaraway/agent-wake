package store

import (
	"database/sql"
	"time"

	"agent-wake/internal/wake/config"
	"agent-wake/internal/wake/schedule"
)

func missSchedules(tx *sql.Tx, now time.Time, reason, predicate string, args ...any) error {
	return advanceSchedules(tx, now, reason, predicate, args...)
}

// AdvanceDue saves missed occurrences and registers runnable work in one transaction.
func (s *Store) AdvanceDue(now, missedThrough time.Time) error {
	return transact(s.db, func(tx *sql.Tx) error {
		if err := missSchedules(tx, now, "paused", `state='paused'`); err != nil {
			return err
		}
		if !missedThrough.IsZero() {
			if err := missSchedules(tx, missedThrough, "sleep", `state='enabled'`); err != nil || !missedThrough.Before(now) {
				return err
			}
		}
		return advanceSchedules(tx, now, "", `state='enabled'`)
	})
}

// advanceSchedules consumes occurrences through now and moves the saved cursor.
func advanceSchedules(tx *sql.Tx, now time.Time, reason, predicate string, args ...any) error {
	rows, err := tx.Query(`SELECT id,revision,next_at,config FROM events WHERE next_at <= ? AND `+
		predicate+` ORDER BY next_at,id`, append([]any{dbTime(now)}, args...)...)
	if err != nil {
		return err
	}
	// cursor holds the oldest unprocessed occurrence and the rule that owns it.
	type cursor struct {
		candidate        // Trigger registration inputs.
		raw       string // Stored rule configuration for calculating future occurrences.
	}
	var due []cursor
	for rows.Next() {
		var c cursor
		var at string
		if err := rows.Scan(&c.eventID, &c.revision, &at, &c.raw); err != nil {
			rows.Close()
			return err
		}
		c.at, err = time.Parse(dbTimeLayout, at)
		if err != nil {
			rows.Close()
			return err
		}
		due = append(due, c)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range due {
		cfg, err := config.ParseStored(c.raw)
		if err != nil {
			return err
		}
		var next func(time.Time) time.Time
		if cfg.Trigger.Cron != "" {
			next, err = schedule.ParseCron(cfg.Trigger.Cron, cfg.Trigger.Timezone)
			if err != nil {
				return err
			}
		}
		for !c.at.IsZero() && !c.at.After(now) {
			if reason == "" {
				c.sourceID = c.at.UTC().Format(time.RFC3339Nano)
				if _, _, err := registerCandidate(tx, c.candidate, now); err != nil {
					return err
				}
			} else if _, err := tx.Exec(`INSERT INTO missed_schedules(event_id,scheduled_at,reason) VALUES(?,?,?)
				ON CONFLICT(event_id,scheduled_at) DO NOTHING`, c.eventID, dbTime(c.at), reason); err != nil {
				return err
			}
			if next == nil {
				c.at = time.Time{}
			} else {
				c.at = next(c.at)
			}
		}
		if cfg.Trigger.Cron != "" || reason != "" {
			if _, err := tx.Exec(`UPDATE events SET next_at=?,consumed=? WHERE id=?`,
				cursorValue(c.at), cfg.Mode == "once", c.eventID); err != nil {
				return err
			}
		}
	}
	return nil
}
