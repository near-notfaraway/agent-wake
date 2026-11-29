package trigger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"agent-wake/internal/wake/store"
)

// scanFiles records stable file changes since the current watch baseline.
func (w *triggerWatch) scanFiles(ctx context.Context, db *store.Store, e store.Event, now time.Time, report func(string, error)) error {
	// An epoch also records pause/resume and rule changes between polls.
	if w.fileEpoch != e.FileEpoch {
		w.files = nil
		w.fileEpoch = e.FileEpoch
	}
	t := e.Config.Trigger
	entries, err := os.ReadDir(t.Directory)
	if err != nil {
		report("read watched directory", err)
		w.files = nil
		return db.RecordTriggerError(e, now, "cannot read watched directory")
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
				report("read watched file", err)
				if err := db.RecordTriggerError(e, now, "cannot read watched file"); err != nil {
					return err
				}
			}
			if digest != "" && ctx.Err() == nil {
				data, _ := json.Marshal(map[string]string{"path": name, "sha256": digest})
				accepted, err := db.RegisterObserved(e, name+":"+digest, now, data)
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

// fileState tracks one observed version of a file.
type fileState struct {
	info  os.FileInfo // Identity and metadata of the observed version.
	since time.Time   // Time at which this version was first seen.
	done  bool        // Whether this version needs no further checks.
}

func sameFileVersion(a, b os.FileInfo) bool {
	return a != nil && b != nil && b.Mode().IsRegular() && os.SameFile(a, b) &&
		a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

// fileDigest hashes a file only if its observed version is still current.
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

// cancelReader stops incremental file reads once the check is canceled.
type cancelReader struct {
	ctx context.Context // Lifetime of the observation.
	r   io.Reader       // Source being read.
}

func (r cancelReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
