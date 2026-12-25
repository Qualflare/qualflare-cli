package qualflare

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// layout is a report folder with one file beside it that is not part of it.
func layout(t *testing.T) (report, outside string) {
	t.Helper()
	root := t.TempDir()
	report = filepath.Join(root, "results")
	outside = filepath.Join(root, "elsewhere.png")
	if err := os.MkdirAll(filepath.Join(report, "attachments"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{outside, filepath.Join(report, "shot.png"), filepath.Join(report, "attachments", "a.png")} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return report, outside
}

func symlink(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Skipf("cannot create a symbolic link here: %v", err)
	}
}

// localPathFor parses a one-attachment report in dir and returns the path that
// would be uploaded for it.
func localPathFor(t *testing.T, dir, field, value string) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{"framework": "playwright", "suites": []any{map[string]any{
		"name": "s", "cases": []any{map[string]any{"name": "t", "status": "passed",
			"attachments": []any{map[string]any{"name": "a", field: value}}}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "report.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	suite, err := New().ParsePath(path)
	if err != nil {
		t.Fatal(err)
	}
	return suite.Cases[0].Attachments[0].LocalPath
}

func TestParserDoesNotOfferFilesOutsideTheReportFolder(t *testing.T) {
	for _, field := range []string{"localImagePath", "localVideoPath", "localTracePath"} {
		t.Run(field, func(t *testing.T) {
			dir, outside := layout(t)
			symlink(t, outside, filepath.Join(dir, "file-link.png"))
			symlink(t, filepath.Dir(outside), filepath.Join(dir, "dir-link"))
			symlink(t, filepath.Join(filepath.Dir(outside), "not-there"), filepath.Join(dir, "dangling.png"))

			for _, value := range []string{
				"../elsewhere.png",
				"attachments/../../elsewhere.png",
				outside,
				"file-link.png",
				"dir-link/elsewhere.png",
				"dangling.png",
			} {
				if got := localPathFor(t, dir, field, value); got != "" {
					t.Errorf("%q: would upload %q", value, got)
				}
			}
		})
	}
}

func TestParserKeepsFilesInsideTheReportFolder(t *testing.T) {
	dir, _ := layout(t)
	for _, value := range []string{"shot.png", "attachments/a.png", "./shot.png", "not-written.png"} {
		if got, want := localPathFor(t, dir, "localImagePath", value), filepath.Join(dir, value); got != want {
			t.Errorf("%q: LocalPath = %q, want %q", value, got, want)
		}
	}

	// A link that stays inside the folder, and a folder reached through a link.
	symlink(t, "shot.png", filepath.Join(dir, "alias.png"))
	if got, want := localPathFor(t, dir, "localImagePath", "alias.png"), filepath.Join(dir, "alias.png"); got != want {
		t.Errorf("link inside the folder: LocalPath = %q, want %q", got, want)
	}
	linked := filepath.Join(filepath.Dir(dir), "linked-results")
	symlink(t, dir, linked)
	for _, value := range []string{"shot.png", "alias.png"} {
		if got, want := localPathFor(t, linked, "localImagePath", value), filepath.Join(linked, value); got != want {
			t.Errorf("linked folder, %q: LocalPath = %q, want %q", value, got, want)
		}
	}
}
