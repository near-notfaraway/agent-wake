package wake

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"agent-wake/internal/wake/config"
	"agent-wake/internal/wake/store"
	"agent-wake/internal/wake/trigger"
)

// hooks authenticates a webhook and records its delivery once per source key.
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
	hash, revision, err := s.store.WebhookTarget(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		fail(404, "not_found", "webhook not found")
		return
	}
	if err != nil {
		logInternalError("read webhook", err)
		fail(503, "service_unavailable", "webhook could not be read")
		return
	}
	headers := r.Header.Values("Authorization")
	var scheme, token string
	if len(headers) == 1 {
		scheme, token, _ = strings.Cut(headers[0], " ")
	}
	if !strings.EqualFold(scheme, "bearer") || subtle.ConstantTimeCompare([]byte(hash), []byte(config.HashToken(token))) != 1 {
		w.Header().Set("WWW-Authenticate", "Bearer")
		fail(401, "unauthorized", "invalid bearer token")
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, trigger.MaxPayloadBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		fail(413, "payload_too_large", "body exceeds 64 KiB")
		return
	}
	if err != nil {
		fail(400, "invalid_argument", "unreadable body")
		return
	}
	source, data, err := trigger.ParsePayload(raw)
	if err != nil {
		fail(400, "invalid_argument", "expected source_id and optional context object")
		return
	}
	now := time.Now()
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		fail(503, "service_unavailable", "service is shutting down")
		return
	}
	executionID, duplicate, err := s.store.RegisterTrigger(id, source, revision, now, now, data)
	s.mu.Unlock()
	switch p := requestProblem(err); {
	case p != nil && p.Code == "conflict":
		reply(409, "", p)
	case err != nil:
		logInternalError("commit webhook", err)
		fail(503, "service_unavailable", "could not commit webhook")
	case duplicate:
		reply(200, executionID, nil)
	default:
		reply(202, executionID, nil)
	}
}
