package auth

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// resetPermSeams gives the test a fresh once-guard and restores the seams it
// may replace.
func resetPermSeams(t *testing.T) {
	t.Helper()
	oldGOOS, oldChmod := permGOOS, chmodFn
	permWarned.Store(false)
	t.Cleanup(func() {
		permGOOS, chmodFn = oldGOOS, oldChmod
		permWarned.Store(false)
	})
}

// captureStderr runs fn with os.Stderr sent to a temp file and returns what
// was written.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stderr-*")
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stderr
	os.Stderr = f
	defer func() { os.Stderr = old }()
	fn()
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	return string(b)
}

// writeStoreFile writes a minimal store at dir/config.toml with the given
// mode, set explicitly so the umask does not change it.
func writeStoreFile(t *testing.T, dir string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("schema_version = 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func skipOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix permission bits")
	}
}

func modeOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func linesWithPrefix(out, prefix string) int {
	n := 0
	for line := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(line, prefix) {
			n++
		}
	}
	return n
}

func TestLoad_FixesLooseFileMode(t *testing.T) {
	skipOnWindows(t)
	resetPermSeams(t)
	path := writeStoreFile(t, t.TempDir(), 0o644)

	out := captureStderr(t, func() {
		if _, err := Load(path); err != nil {
			t.Fatalf("Load: %v", err)
		}
	})

	if got := modeOf(t, path); got != 0o600 {
		t.Errorf("file mode = %04o, want 0600", got)
	}
	want := "note: restricted " + path + " to 0600 (it was group/world-accessible)\n"
	if out != want {
		t.Errorf("stderr = %q, want exactly %q", out, want)
	}
	if n := linesWithPrefix(out, "note:"); n != 1 {
		t.Errorf("note lines = %d, want 1", n)
	}
}

func TestLoad_WarnsOncePerProcess(t *testing.T) {
	skipOnWindows(t)
	resetPermSeams(t)
	path := writeStoreFile(t, t.TempDir(), 0o644)

	out := captureStderr(t, func() {
		if _, err := Load(path); err != nil {
			t.Fatalf("first Load: %v", err)
		}
		// Loosen it again, as FreshToken's second Load under the lock could
		// meet it, so only the once-guard can keep the second message out.
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err != nil {
			t.Fatalf("second Load: %v", err)
		}
	})

	if n := strings.Count(out, "\n"); n != 1 {
		t.Errorf("stderr has %d lines, want 1:\n%s", n, out)
	}
	if got := modeOf(t, path); got != 0o600 {
		t.Errorf("file mode = %04o, want 0600 (still tightened after the message was spent)", got)
	}
}

func TestLoad_NoWarningOnWindows(t *testing.T) {
	resetPermSeams(t)
	permGOOS = "windows"
	chmodCalls := 0
	chmodFn = func(string, os.FileMode) error {
		chmodCalls++
		return nil
	}
	path := writeStoreFile(t, t.TempDir(), 0o666)
	before := modeOf(t, path)

	out := captureStderr(t, func() {
		if _, err := Load(path); err != nil {
			t.Fatalf("Load: %v", err)
		}
	})

	if out != "" {
		t.Errorf("stderr = %q, want nothing on Windows", out)
	}
	if chmodCalls != 0 {
		t.Errorf("chmod called %d times on Windows, want 0", chmodCalls)
	}
	if got := modeOf(t, path); got != before {
		t.Errorf("file mode = %04o, want untouched %04o", got, before)
	}
}

func TestLoad_DirectoryTightened(t *testing.T) {
	skipOnWindows(t)
	resetPermSeams(t)
	dir := filepath.Join(t.TempDir(), "qualflare")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := writeStoreFile(t, dir, 0o600)

	out := captureStderr(t, func() {
		if _, err := Load(path); err != nil {
			t.Fatalf("Load: %v", err)
		}
	})

	if got := modeOf(t, dir); got != 0o700 {
		t.Errorf("dir mode = %04o, want 0700", got)
	}
	if out != "" {
		t.Errorf("stderr = %q, want nothing for a directory tightened without trouble", out)
	}
}

func TestLoad_ChmodFailureWarns(t *testing.T) {
	skipOnWindows(t)
	resetPermSeams(t)
	chmodFn = func(string, os.FileMode) error { return errors.New("operation not permitted") }
	path := writeStoreFile(t, t.TempDir(), 0o644)

	var loaded *Store
	out := captureStderr(t, func() {
		for range 2 {
			s, err := Load(path)
			if err != nil {
				t.Fatalf("Load must still succeed when chmod fails: %v", err)
			}
			loaded = s
		}
	})

	if loaded == nil {
		t.Fatal("Load returned no store")
	}
	if n := linesWithPrefix(out, "warning: "); n != 1 {
		t.Errorf("warning lines = %d, want 1:\n%s", n, out)
	}
	if !strings.Contains(out, "warning: "+path+" is group/world-accessible (mode 0644)") {
		t.Errorf("stderr lacks the existing warning text:\n%s", out)
	}
	if strings.Contains(out, "note:") {
		t.Errorf("stderr has a note although chmod failed:\n%s", out)
	}
	if got := modeOf(t, path); got != 0o644 {
		t.Errorf("file mode = %04o, want 0644 (chmod failed)", got)
	}
}
