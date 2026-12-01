package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ListSystemEvents reads the rules used to establish the system listener at startup.
func (s *Store) ListSystemEvents(ctx context.Context) ([]Event, error) {
	rows, err := s.db.QueryContext(ctx, eventSelect+` WHERE e.state='enabled' AND e.consumed=0
		AND json_extract(e.config,'$.trigger.type')='system'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rules []Event
	for rows.Next() {
		event, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		rules = append(rules, event)
	}
	return rules, rows.Err()
}

// RecordCondition updates the baseline and registers a rising edge atomically.
func (s *Store) RecordCondition(e Event, now time.Time, value bool) error {
	return transact(s.db, func(tx *sql.Tx) error {
		var previous sql.NullBool
		var sequence int64
		err := tx.QueryRow(`SELECT condition_value,condition_sequence FROM events
			WHERE id=? AND revision=? AND state='enabled' AND consumed=0`, e.ID, e.Revision).Scan(&previous, &sequence)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil || (previous.Valid && previous.Bool == value) {
			return err
		}
		if value {
			sequence++
			if _, _, err := registerCandidate(tx, candidate{e.ID, fmt.Sprint(sequence), e.Revision, now, nil}, now); err != nil {
				return err
			}
		}
		_, err = tx.Exec(`UPDATE events SET condition_value=?,condition_sequence=? WHERE id=?`, value, sequence, e.ID)
		return err
	})
}

// RegisterObserved records a local trigger unless the observed rule is stale.
func (s *Store) RegisterObserved(e Event, source string, at time.Time, data json.RawMessage) (bool, error) {
	accepted := false
	err := transact(s.db, func(tx *sql.Tx) error {
		_, _, err := registerCandidate(tx, candidate{e.ID, source, e.Revision, at, data}, time.Now())
		var p *Error
		if errors.As(err, &p) && p.Code == "conflict" {
			return nil // Old observations cannot affect a changed, disabled, or consumed rule.
		}
		accepted = err == nil
		return err
	})
	return accepted && err == nil, err
}

// RecordTriggerError saves the failure only if the observed rule is still current.
func (s *Store) RecordTriggerError(e Event, now time.Time, reason string) error {
	_, err := s.db.Exec(`INSERT INTO trigger_errors(event_id,revision,occurred_at,reason)
		SELECT id,revision,?,? FROM events WHERE id=? AND revision=? AND state='enabled' AND consumed=0`,
		dbTime(now), reason, e.ID, e.Revision)
	return err
}
