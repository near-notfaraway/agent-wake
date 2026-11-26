package wake

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"
)

func triggerData(raw []byte) (string, json.RawMessage, error) {
	var id string
	var data json.RawMessage
	if !utf8.Valid(raw) || len(raw) > MaxEventBytes {
		return "", nil, fmt.Errorf("trigger must be UTF-8 JSON of at most 64 KiB")
	}
	if err := decodeObject(raw, map[string]any{"source_id": &id, "context": &data}); err != nil {
		return "", nil, err
	}
	if strings.TrimSpace(id) == "" || strings.ContainsRune(id, 0) {
		return "", nil, fmt.Errorf("source_id must be a nonempty string without NUL")
	}
	if len(data) > 0 && bytes.TrimSpace(data)[0] != '{' {
		return "", nil, fmt.Errorf("context must be a JSON object")
	}
	return id, data, nil
}

func (s *service) hooks(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	reply := func(status int, id string, problem *Problem) {
		w.WriteHeader(status)
		out := Envelope{Error: problem}
		if problem == nil {
			out.Data = map[string]string{"execution_id": id}
		}
		_ = json.NewEncoder(w).Encode(out)
	}
	fail := func(status int, code, message string) { reply(status, "", &Problem{code, message}) }
	id, ok := strings.CutPrefix(r.URL.Path, "/v1/hooks/")
	if !ok || len(id) != 32 || strings.ContainsFunc(id, func(r rune) bool {
		return !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f')
	}) {
		fail(404, "not_found", "webhook not found")
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		fail(405, "method_not_allowed", "expected POST")
		return
	}
	var hash string
	var revision int64
	err := s.db.QueryRowContext(r.Context(), `SELECT hook_token_hash,revision FROM events
		WHERE id=? AND hook_token_hash!=''`, id).Scan(&hash, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		fail(404, "not_found", "webhook not found")
		return
	}
	if err != nil {
		fail(503, "service_unavailable", "webhook could not be read")
		return
	}
	headers := r.Header.Values("Authorization")
	var scheme, token string
	if len(headers) == 1 {
		scheme, token, _ = strings.Cut(headers[0], " ")
	}
	if !strings.EqualFold(scheme, "bearer") || subtle.ConstantTimeCompare([]byte(hash), []byte(hashToken(token))) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(401, "unauthorized", "invalid bearer token")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, MaxEventBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		fail(413, "payload_too_large", "body exceeds 64 KiB")
		return
	}
	if err != nil {
		fail(400, "invalid_argument", "unreadable body")
		return
	}
	source, data, err := triggerData(raw)
	if err != nil {
		fail(400, "invalid_argument", "expected source_id and optional context object")
		return
	}
	now := time.Now()
	var executionID string
	var duplicate bool
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		fail(503, "service_unavailable", "service is shutting down")
		return
	}
	err = transact(s.db, func(tx *sql.Tx) error {
		var err error
		executionID, duplicate, err = registerCandidate(tx, candidate{id, source, revision, now, data}, now)
		return err
	})
	s.mu.Unlock()
	var p *Problem
	switch {
	case errors.As(err, &p) && p.Code == "conflict":
		reply(409, "", p)
	case err != nil:
		fail(503, "service_unavailable", "could not commit webhook")
	case duplicate:
		reply(200, executionID, nil)
	default:
		reply(202, executionID, nil)
	}
}

func runCommand(ctx context.Context, cfg commandConfig, dir string, stdin io.Reader, stdout io.Writer) error {
	ctx, cancel := context.WithTimeout(ctx, time.Duration(cfg.TimeoutSeconds)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, cfg.Command, cfg.Args...)
	cmd.Dir, cmd.Stdin, cmd.Stdout = dir, stdin, stdout
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		} else {
			return err
		}
	}
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

type limitedOutput struct{ buffer bytes.Buffer }

func (b *limitedOutput) Write(p []byte) (int, error) {
	if len(p) > MaxEventBytes-b.buffer.Len() {
		return 0, errors.New("script output exceeds 64 KiB")
	}
	return b.buffer.Write(p)
}

func observeCommand(ctx context.Context, db *sql.DB, e event) error {
	t := e.Config.Trigger
	var output limitedOutput
	var stdout io.Writer
	if t.Type == "script" {
		stdout = &output
	}
	err := runCommand(ctx, t.commandConfig, e.Config.WorkDir, nil, stdout)
	if ctx.Err() != nil {
		return nil
	}
	now := time.Now()
	if t.Type == "condition" {
		var exit *exec.ExitError
		if err == nil || (errors.As(err, &exit) && exit.ExitCode() == 1) {
			return recordCondition(db, e, now, err == nil)
		}
	} else if err == nil {
		if output.buffer.Len() == 0 {
			return nil
		}
		var id string
		var data json.RawMessage
		id, data, err = triggerData(output.buffer.Bytes())
		if err == nil {
			_, err := registerObserved(db, e, id, now, data)
			return err
		}
	}
	return recordTriggerError(db, e, now, err.Error())
}

func recordCondition(db *sql.DB, e event, now time.Time, value bool) error {
	return transact(db, func(tx *sql.Tx) error {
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

func registerObserved(db *sql.DB, e event, source string, at time.Time, data json.RawMessage) (bool, error) {
	accepted := false
	err := transact(db, func(tx *sql.Tx) error {
		_, _, err := registerCandidate(tx, candidate{e.ID, source, e.Revision, at, data}, time.Now())
		var p *Problem
		if errors.As(err, &p) && p.Code == "conflict" {
			return nil // Old observations cannot affect a changed, disabled, or consumed rule.
		}
		accepted = err == nil
		return err
	})
	return accepted && err == nil, err
}

func recordTriggerError(db *sql.DB, e event, now time.Time, reason string) error {
	_, err := db.Exec(`INSERT INTO trigger_errors(event_id,revision,occurred_at,reason)
		SELECT id,revision,?,? FROM events WHERE id=? AND revision=? AND state='enabled' AND consumed=0`,
		dbTime(now), reason, e.ID, e.Revision)
	return err
}

type fileState struct {
	info  os.FileInfo
	since time.Time
	done  bool
}

type triggerWatch struct {
	revision  int64
	fileEpoch int64
	files     map[string]fileState
	next      time.Time
	job       <-chan error
}

func (s *service) watchTriggers(ctx context.Context) error {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	var workers sync.WaitGroup
	defer workers.Wait()
	watches := make(map[string]*triggerWatch)
	for {
		events, err := listEvents(s.db)
		if err != nil {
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
				if err := watch.scanFiles(ctx, s.db, e, now); err != nil {
					return err
				}
			} else if !now.Before(watch.next) && ctx.Err() == nil {
				done := make(chan error, 1)
				watch.job = done
				workers.Add(1)
				go func() {
					defer workers.Done()
					done <- observeCommand(ctx, s.db, e)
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

func (w *triggerWatch) scanFiles(ctx context.Context, db *sql.DB, e event, now time.Time) error {
	// An epoch also records pause/resume and rule changes between polls.
	if w.fileEpoch != e.fileEpoch {
		w.files = nil
		w.fileEpoch = e.fileEpoch
	}
	t := e.Config.Trigger
	entries, err := os.ReadDir(t.Directory)
	if err != nil {
		w.files = nil
		return recordTriggerError(db, e, now, "cannot read watched directory")
	}
	next := make(map[string]fileState)
	for _, entry := range entries {
		if ctx.Err() != nil {
			return nil
		}
		name := entry.Name()
		if match, _ := filepath.Match(t.Glob, name); !match {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		state := w.files[name]
		if !sameFileVersion(state.info, info) {
			state = fileState{info, now, w.files == nil}
		}
		if !state.done && now.Sub(state.since) >= 2*time.Second {
			digest, err := fileDigest(ctx, filepath.Join(t.Directory, name), info)
			if err != nil && ctx.Err() == nil {
				if err := recordTriggerError(db, e, now, "cannot read watched file"); err != nil {
					return err
				}
			}
			if digest != "" && ctx.Err() == nil {
				data, _ := json.Marshal(map[string]string{"path": name, "sha256": digest})
				accepted, err := registerObserved(db, e, name+":"+digest, now, data)
				if err != nil {
					return err
				}
				state.done = accepted
			} else {
				state.since = now
			}
		}
		next[name] = state
	}
	w.files = next
	return nil
}

func sameFileVersion(a, b os.FileInfo) bool {
	return a != nil && b != nil && b.Mode().IsRegular() && os.SameFile(a, b) &&
		a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func fileDigest(ctx context.Context, path string, expected os.FileInfo) (string, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", err
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	before, err := f.Stat()
	if err != nil || !sameFileVersion(expected, before) {
		return "", err
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, cancelReader{ctx, f}); err != nil {
		return "", err
	}
	after, err := os.Lstat(path)
	if err != nil || !sameFileVersion(before, after) {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

type cancelReader struct {
	ctx context.Context
	r   io.Reader
}

func (r cancelReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
