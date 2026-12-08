package auth

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const lockHelperEnv = "QF_LOCK_HELPER_PATH"

// TestMain lets the test binary double as the lock-holding helper subprocess.
func TestMain(m *testing.M) {
	if p := os.Getenv(lockHelperEnv); p != "" {
		err := WithFileLock(p, func() error {
			return holdCriticalSection(p + ".marker")
		})
		if err != nil {
			os.Stderr.WriteString(err.Error())
			os.Exit(2)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// holdCriticalSection fails if another holder is inside the section.
func holdCriticalSection(marker string) error {
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_ = f.Close()
	time.Sleep(150 * time.Millisecond)
	return os.Remove(marker)
}

func TestWithFileLock_Serializes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "qualflare", "config.toml")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 2 {
		wg.Go(func() {
			errs <- WithFileLock(path, func() error { return holdCriticalSection(path + ".marker") })
		})
	}
	for range 2 {
		wg.Go(func() {
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=NONE") //nolint:gosec // re-executing the test binary
			cmd.Env = append(os.Environ(), lockHelperEnv+"="+path)
			out, err := cmd.CombinedOutput()
			if err != nil {
				errs <- &helperError{err: err, out: string(out)}
				return
			}
			errs <- nil
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("overlap or failure: %v", err)
		}
	}

	info, err := os.Stat(path + ".lock")
	if err != nil {
		t.Fatalf("lock file missing: %v", err)
	}
	if info.Mode().Perm() != 0o600 && !strings.Contains(strings.ToLower(os.Getenv("OS")), "windows") {
		t.Errorf("lock mode = %o, want 0600", info.Mode().Perm())
	}
}

func TestWithFileLock_ReturnsFnError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.toml")
	want := os.ErrInvalid
	if got := WithFileLock(path, func() error { return want }); !errors.Is(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// Lock is released: a second call must not block.
	if err := WithFileLock(path, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
}

type helperError struct {
	err error
	out string
}

func (e *helperError) Error() string { return e.err.Error() + ": " + e.out }

// On a fresh install the config directory does not exist yet; taking the lock
// must create it (0700) rather than fail.
func TestWithFileLock_CreatesParentDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "fresh", "qualflare")
	path := filepath.Join(dir, "config.toml")
	ran := false
	if err := WithFileLock(path, func() error { ran = true; return nil }); err != nil {
		t.Fatalf("WithFileLock: %v", err)
	}
	if !ran {
		t.Fatal("fn did not run")
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("parent dir not created: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("parent dir mode = %04o, want 0700", info.Mode().Perm())
	}
}

// holdLock takes the lock on path in a goroutine and keeps it until the
// returned release func is called (also on cleanup).
func holdLock(t *testing.T, path string) (release func()) {
	t.Helper()
	held := make(chan struct{})
	done := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		finished <- WithFileLock(path, func() error {
			close(held)
			<-done
			return nil
		})
	}()
	<-held
	var once sync.Once
	release = func() {
		once.Do(func() {
			close(done)
			if err := <-finished; err != nil {
				t.Errorf("holder: %v", err)
			}
		})
	}
	t.Cleanup(release)
	return release
}

func setLockWait(t *testing.T, d time.Duration) {
	t.Helper()
	orig := LockWait
	t.Cleanup(func() { LockWait = orig })
	LockWait = d
}

func TestWithFileLockContext_TimesOutWhenHeld(t *testing.T) {
	path := filepath.Join(t.TempDir(), "qualflare", "config.toml")
	holdLock(t, path)
	setLockWait(t, 150*time.Millisecond)

	ran := false
	start := time.Now()
	err := WithFileLockContext(t.Context(), path, func() error { ran = true; return nil })
	if !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("err = %v, want ErrLockTimeout", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("returned after %s, want within 1s", elapsed)
	}
	if ran {
		t.Error("fn ran without the lock")
	}
}

func TestWithFileLockContext_CancelledContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "qualflare", "config.toml")
	holdLock(t, path)

	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(50*time.Millisecond, cancel)
	ran := false
	start := time.Now()
	err := WithFileLockContext(ctx, path, func() error { ran = true; return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Errorf("returned after %s, want promptly after the cancel", elapsed)
	}
	if ran {
		t.Error("fn ran without the lock")
	}

	// Already cancelled: no attempt, even on a free lock.
	free := filepath.Join(t.TempDir(), "free.toml")
	if err := WithFileLockContext(ctx, free, func() error { ran = true; return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("free lock, cancelled ctx: err = %v, want context.Canceled", err)
	}
	if ran {
		t.Error("fn ran under a cancelled context")
	}
}

func TestWithFileLock_AcquiresAfterRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "qualflare", "config.toml")
	release := holdLock(t, path)
	time.AfterFunc(100*time.Millisecond, release)

	ran := false
	start := time.Now()
	if err := WithFileLock(path, func() error { ran = true; return nil }); err != nil {
		t.Fatalf("WithFileLock: %v", err)
	}
	if !ran {
		t.Fatal("fn did not run")
	}
	if elapsed := time.Since(start); elapsed < 50*time.Millisecond {
		t.Errorf("acquired after %s, before the holder released", elapsed)
	}
}
