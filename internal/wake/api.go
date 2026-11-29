package wake

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"agent-wake/internal/wake/config"
	"agent-wake/internal/wake/store"
)

const MaxEventBytes = 64 << 10

// Problem describes a public service or CLI error.
type Problem struct {
	Code    string `json:"code"`    // Stable category for clients.
	Message string `json:"message"` // Human-readable error message.
}

func (p *Problem) Error() string { return p.Message }

// Envelope carries either the successful response or a public error.
type Envelope struct {
	Data  any      `json:"data,omitempty"`  // Successful response payload.
	Error *Problem `json:"error,omitempty"` // Error returned to the caller.
}

// ServeHTTP maps management results to the public JSON response.
func (s *service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	data, err := s.handle(r)
	if err == nil {
		json.NewEncoder(w).Encode(Envelope{Data: data})
		return
	}
	var p *Problem
	if errors.Is(err, store.ErrNotFound) {
		p = &Problem{"not_found", "record not found"}
	} else if p = requestProblem(err); p == nil {
		logInternalError("management request", err)
		p = &Problem{"internal", "could not complete request"}
	}
	switch p.Code {
	case "invalid_argument":
		w.WriteHeader(http.StatusBadRequest)
	case "not_found":
		w.WriteHeader(http.StatusNotFound)
	case "conflict":
		w.WriteHeader(http.StatusConflict)
	case "service_unavailable":
		w.WriteHeader(http.StatusServiceUnavailable)
	default:
		w.WriteHeader(http.StatusInternalServerError)
	}
	json.NewEncoder(w).Encode(Envelope{Error: p})
}

// handle routes a management request to the corresponding service operation.
func (s *service) handle(r *http.Request) (any, error) {
	id := r.URL.Query().Get("id")
	switch r.Method + " " + r.URL.Path {
	case "GET /event":
		return s.store.GetEvent(r.Context(), id)
	case "GET /events":
		return s.store.ListEvents(r.Context())
	case "GET /executions":
		return s.store.ListExecutions(r.Context(), r.URL.Query().Get("event_id"))
	case "GET /execution":
		return s.store.GetExecution(r.Context(), id)
	case "POST /stop", "POST /continue":
		value := r.URL.Query().Get("confirm_exited")
		if value != "" && value != "true" {
			return nil, &Problem{"invalid_argument", "confirm_exited must be true when supplied"}
		}
		return s.manageExecution(r.Context(), id, r.URL.Path == "/continue", value == "true")
	case "POST /events", "POST /event/update":
		return s.saveEvent(r, id)
	case "POST /event/pause", "POST /event/resume", "POST /event/cancel":
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closing {
			return nil, &Problem{"service_unavailable", "service is shutting down"}
		}
		return s.store.ManageEvent(id, r.URL.Path[len("/event/"):], nil, time.Now())
	default:
		return nil, &Problem{"invalid_argument", "unsupported operation"}
	}
}

// saveEvent validates and applies a rule change unless shutdown has begun.
func (s *service) saveEvent(r *http.Request, id string) (any, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, MaxEventBytes+1))
	if err != nil || len(raw) > MaxEventBytes {
		return nil, &Problem{"invalid_argument", "event JSON is unreadable or exceeds 64 KiB"}
	}
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return nil, &Problem{"service_unavailable", "service is shutting down"}
	}
	if r.URL.Path == "/event/update" {
		defer s.mu.Unlock()
		return s.store.ManageEvent(id, "update", raw, time.Now())
	}
	s.mu.Unlock()
	cfg, err := config.Parse(raw)
	if err != nil {
		return nil, &Problem{"invalid_argument", err.Error()}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return nil, &Problem{"service_unavailable", "service is shutting down"}
	}
	now := time.Now()
	if !cfg.Trigger.At.IsZero() && !cfg.Trigger.At.After(now) {
		return nil, &Problem{"invalid_argument", "at must be in the future"}
	}
	return s.store.CreateEvent(cfg, now)
}

// requestProblem translates a rejected storage operation to the existing API error.
func requestProblem(err error) *Problem {
	var p *Problem
	if errors.As(err, &p) {
		return p
	}
	var rejected *store.Error
	if errors.As(err, &rejected) {
		return &Problem{Code: rejected.Code, Message: rejected.Message}
	}
	return nil
}
