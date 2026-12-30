package manager

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// ErrLockHeld indicates another process holds the per-camera lock.
var ErrLockHeld = errors.New("camera lock held by another ptpdrop process")

// AcquireCameraLock takes an advisory flock on <state_dir>/locks/<camera>.lock.
// Caller must close the returned file to release the lock.
func AcquireCameraLock(stateDir, camera string, blocking bool) (*os.File, error) {
	dir := filepath.Join(stateDir, "locks")
	if err := os.MkdirAll(dir, 0o775); err != nil {
		return nil, fmt.Errorf("creating lock directory: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(dir, camera+".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("opening camera lock file: %w", err)
	}
	how := syscall.LOCK_EX
	if !blocking {
		how |= syscall.LOCK_NB
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return nil, fmt.Errorf("%w (%s)", ErrLockHeld, camera)
		}
		return nil, fmt.Errorf("locking camera file: %w", err)
	}
	return f, nil
}
