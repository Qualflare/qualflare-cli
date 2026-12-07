package auth

import (
	"context"
	"time"
)

// LockWait is how long WithFileLockContext waits for another qf process to
// release the credentials lock before it gives up with ErrLockTimeout. A var so
// tests can shorten it.
var LockWait = 60 * time.Second

// lockPollInterval is the pause between two non-blocking lock attempts.
const lockPollInterval = 25 * time.Millisecond

// WithFileLock is WithFileLockContext without a context: the wait is bounded by
// LockWait only.
func WithFileLock(path string, fn func() error) error {
	return WithFileLockContext(context.Background(), path, fn)
}

// pollLock calls try, which attempts the lock without blocking, every
// lockPollInterval until it acquires the lock or fails. It returns ctx's error
// once ctx is done (before the first attempt too) and ErrLockTimeout once
// LockWait has passed.
func pollLock(ctx context.Context, try func() (acquired bool, err error)) error {
	deadline := time.NewTimer(LockWait)
	defer deadline.Stop()
	tick := time.NewTicker(lockPollInterval)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		acquired, err := try()
		if err != nil || acquired {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return ErrLockTimeout
		case <-tick.C:
		}
	}
}
