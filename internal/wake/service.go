package wake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"agent-wake/internal/wake/sleep"
	"agent-wake/internal/wake/store"
	"agent-wake/internal/wake/trigger"
)

// logInternalError reports typed causes without leaking request or subprocess data.
func logInternalError(operation string, err error) {
	if err == nil || errors.Is(err, context.Canceled) {
		return
	}
	cause := fmt.Sprintf("%T", err)
	var syntax *json.SyntaxError
	var exit *exec.ExitError
	var errno syscall.Errno
	switch sqliteCause := store.SQLiteCause(err); {
	case errors.Is(err, context.DeadlineExceeded):
		cause = "deadline_exceeded"
	case errors.Is(err, store.ErrNotFound):
		cause = "record_not_found"
	case sqliteCause != "":
		cause = sqliteCause
	case errors.As(err, &syntax):
		cause = fmt.Sprintf("invalid_json offset=%d", syntax.Offset)
	case errors.As(err, &exit):
		cause = fmt.Sprintf("command_exit code=%d", exit.ExitCode())
	case errors.As(err, &errno):
		cause = fmt.Sprintf("system errno=%d", errno)
	}
	log.Printf("%s: cause=%s", operation, cause)
}

var errConflict = &Problem{"conflict", "a foreground service already owns this data directory or socket"}

// service coordinates requests, triggers and Agent processes.
type service struct {
	store   *store.Store         // Durable state shared by the workers.
	runners Runners              // Configured Agent adapters.
	fatal   chan error           // Worker errors that require shutdown.
	boot    string               // Boot identity saved with each attempt.
	system  *trigger.SystemWatch // Native application lifecycle observer.

	mu      sync.Mutex          // Serializes dispatch, mutations and shutdown.
	active  map[string]*running // Attempts the current process can cancel.
	closing bool                // Whether the service rejects new work.
}

// Serve recovers durable state, serves requests and drains workers on shutdown.
func Serve(ctx context.Context, dir string, runners Runners, webhookPort int, ready func() error) error {
	socket, err := SocketPath(dir)
	if err != nil {
		return &Problem{"invalid_argument", err.Error()}
	}
	dir = filepath.Clean(dir)
	if err := runners.Validate(); err != nil {
		return err
	}
	lock, err := acquireLock(dir)
	if err != nil {
		return err
	}
	defer lock.Close()
	monitor := sleep.Open()
	defer monitor.Close()
	tracker := sleep.NewTracker(monitor.Sample())
	started := time.Now()
	dbPath := filepath.Join(dir, "wake.db")
	dbFile, err := privateFile(dbPath)
	if err != nil {
		return err
	}
	dbFile.Close()
	db, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	l, err := listen(socket)
	if err != nil {
		return err
	}
	defer l.Close()
	var hookListener net.Listener
	if webhookPort != 0 {
		hookListener, err = listenHooks(webhookPort)
		if err != nil {
			return fmt.Errorf("listen for loopback webhooks: %w", err)
		}
		defer hookListener.Close()
	}
	boot := bootID()
	if err := db.Recover(started, boot); err != nil {
		return fmt.Errorf("recover schedules: %w", err)
	}
	system := trigger.NewSystemWatch()
	rules, err := db.ListSystemEvents(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("load system rules: %w", err)
	}
	for _, rule := range rules {
		system.Apply(rule)
	}
	if ready != nil {
		if err := ready(); err != nil {
			return fmt.Errorf("notify readiness: %w", err)
		}
	}
	s := &service{store: db, runners: runners, boot: boot, active: make(map[string]*running), fatal: make(chan error, 2), system: system}
	server := &http.Server{
		Handler: s, ReadTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, MaxHeaderBytes: 8 << 10,
	}
	server.SetKeepAlivesEnabled(false)
	serving := make(chan error, 5)
	go func() { serving <- server.Serve(l) }()
	var hooks *http.Server
	if hookListener != nil {
		hooks = &http.Server{
			Handler: http.HandlerFunc(s.hooks), ReadTimeout: 5 * time.Second,
			WriteTimeout: 5 * time.Second, MaxHeaderBytes: 8 << 10,
		}
		hooks.SetKeepAlivesEnabled(false)
		go func() { serving <- hooks.Serve(hookListener) }()
	}

	watchCtx, stopWatches := context.WithCancel(ctx)
	var watches sync.WaitGroup
	watchLocalTriggers := func(ctx context.Context) error {
		return trigger.Watch(ctx, s.store, logInternalError)
	}
	for _, watch := range []func(context.Context) error{watchLocalTriggers, s.watchNotifications, func(ctx context.Context) error {
		return system.Run(ctx, db)
	}} {
		watches.Add(1)
		go func() {
			defer watches.Done()
			if err := watch(watchCtx); err != nil {
				serving <- err
			}
		}()
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	runErr := s.loop(ctx, ticker.C, serving, monitor, &tracker)
	stopWatches()
	s.mu.Lock()
	s.closing = true
	active := make([]*running, 0, len(s.active))
	for _, job := range s.active {
		active = append(active, job)
		job.cancel()
	}
	s.mu.Unlock()
	// Give in-flight stops a chance to return their saved outcome, but do not wait on unread responses.
	drain, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	shutdownErr := server.Shutdown(drain)
	if errors.Is(shutdownErr, context.DeadlineExceeded) {
		shutdownErr = server.Close()
	}
	if hooks != nil {
		if err := hooks.Shutdown(drain); errors.Is(err, context.DeadlineExceeded) {
			shutdownErr = errors.Join(shutdownErr, hooks.Close())
		} else {
			shutdownErr = errors.Join(shutdownErr, err)
		}
	}
	cancel()
	for _, job := range active {
		// Disconnecting a client cannot replace waiting for the direct child and the committed outcome.
		<-job.done
	}
	watches.Wait()
	select {
	case err := <-s.fatal:
		runErr = errors.Join(runErr, err)
	default:
	}
	return errors.Join(runErr, shutdownErr)
}

func listenHooks(port int) (net.Listener, error) {
	if port < 0 || port > 65535 {
		return nil, fmt.Errorf("webhook port must be between 1 and 65535")
	}
	return net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
}
