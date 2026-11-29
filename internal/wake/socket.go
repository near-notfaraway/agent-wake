package wake

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

func SocketPath(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", fmt.Errorf("--data-dir must be an absolute path")
	}
	p := filepath.Join(dir, "control.sock")
	if len(p) > 103 {
		return "", fmt.Errorf("Unix socket path exceeds 103 bytes; choose a shorter --data-dir")
	}
	return p, nil
}

func privateMode(info os.FileInfo, mode os.FileMode) bool {
	return info.Mode() == mode && info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid())
}

func checkPrivate(path string, mode os.FileMode) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !privateMode(info, mode) {
		return fmt.Errorf("%s must be owned by this user and have mode %s", path, mode)
	}
	return nil
}

func CheckSocket(dir, path string) error {
	if err := checkPrivate(filepath.Clean(dir), os.ModeDir|0700); err != nil {
		return err
	}
	return checkPrivate(path, os.ModeSocket|0600)
}

func privateFile(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0600)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil || !privateMode(info, 0600) {
		f.Close()
		return nil, fmt.Errorf("%s must be a private regular file", path)
	}
	return f, nil
}

func acquireLock(dir string) (*os.File, error) {
	return lockDataDir(dir, "service.lock", true)
}

// LockLaunch serializes service registration without blocking foreground startup.
func LockLaunch(dir string, create bool) (*os.File, error) {
	// Keep the existing lock filename so older clients still share the lock.
	return lockDataDir(dir, "launch-agent.lock", create)
}

// lockDataDir takes an exclusive lock in the private service directory.
func lockDataDir(dir, name string, create bool) (*os.File, error) {
	if create {
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	if err := checkPrivate(dir, os.ModeDir|0700); err != nil {
		return nil, err
	}
	f, err := privateFile(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	// Hold the lock until after closing the socket; the persistent inode is never unlinked.
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			if name != "service.lock" {
				return nil, &Problem{"conflict", "a service registration operation already owns this data directory"}
			}
			return nil, errConflict
		}
		return nil, err
	}
	return f, nil
}

// listen replaces a stale socket only when its path is safe to reuse.
func listen(path string) (*net.UnixListener, error) {
	if err := checkPrivate(path, os.ModeSocket|0600); err == nil {
		dialer := net.Dialer{Timeout: time.Second}
		conn, dialErr := dialer.DialContext(context.Background(), "unix", path)
		if dialErr == nil {
			conn.Close()
			return nil, errConflict
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) {
			return nil, dialErr
		}
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}
