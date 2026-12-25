package reportdir

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func link(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Skipf("symbolic links cannot be created here: %v", err)
	}
}

func TestResolve(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "report")
	write(t, filepath.Join(dir, "shot.png"))
	write(t, filepath.Join(dir, "attachments", "video.mp4"))
	write(t, filepath.Join(root, "outside", "other.png"))

	for name, tc := range map[string]struct {
		rel  string
		want error
	}{
		"a file in the folder":         {"shot.png", nil},
		"a file in a folder below":     {"attachments/video.mp4", nil},
		"up and back in":               {"attachments/../shot.png", nil},
		"a missing file":               {"gone/missing.png", nil},
		"a parent folder":              {"../outside/other.png", ErrOutside},
		"a parent folder, less direct": {"attachments/../../outside/other.png", ErrOutside},
		"an absolute path":             {filepath.Join(root, "outside", "other.png"), ErrOutside},
		"an empty path":                {"", ErrOutside},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := Resolve(tc.rel, dir)
			if !errors.Is(err, tc.want) {
				t.Fatalf("Resolve(%q) error = %v, want %v", tc.rel, err, tc.want)
			}
			if want := filepath.Join(dir, tc.rel); err == nil && got != want {
				t.Errorf("Resolve(%q) = %q, want %q", tc.rel, got, want)
			}
		})
	}
}

func TestResolve_Links(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "report")
	write(t, filepath.Join(dir, "shot.png"))
	write(t, filepath.Join(root, "outside", "other.png"))
	link(t, filepath.Join(dir, "shot.png"), filepath.Join(dir, "inside.png"))
	link(t, filepath.Join(root, "outside", "other.png"), filepath.Join(dir, "file.png"))
	link(t, filepath.Join(root, "outside"), filepath.Join(dir, "folder"))
	link(t, filepath.Join(root, "nowhere"), filepath.Join(dir, "broken.png"))

	for rel, want := range map[string]error{
		"inside.png":       nil,
		"file.png":         ErrOutside,
		"folder/other.png": ErrOutside,
		"broken.png":       ErrOutside,
	} {
		if _, err := Resolve(rel, dir); !errors.Is(err, want) {
			t.Errorf("Resolve(%q) error = %v, want %v", rel, err, want)
		}
	}

	// The report folder itself may be reached through a link.
	link(t, dir, filepath.Join(root, "linked-report"))
	if _, err := Resolve("inside.png", filepath.Join(root, "linked-report")); err != nil {
		t.Errorf("a report folder that is a link: %v", err)
	}
}

func TestStaysInside_FolderGone(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "file"))
	if staysInside(filepath.Join(root, "file"), filepath.Join(root, "gone")) {
		t.Error("a file counts as inside a folder that does not exist")
	}
}
