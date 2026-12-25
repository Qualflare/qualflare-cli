package allure

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveAttachmentsDoesNotReadLinksOutOfTheResultsFolder(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "results")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "elsewhere")
	for _, f := range []string{outside, filepath.Join(dir, "own.txt")} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range map[string]string{"a.txt": outside, "a.png": outside, "in.txt": "own.txt"} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Skipf("cannot create a symbolic link here: %v", err)
		}
	}

	got := resolveAttachments([]attachment{
		{Source: "a.txt", Type: "text/plain"},
		{Source: "a.png", Type: "image/png"},
		{Source: "in.txt", Type: "text/plain"},
	}, dir)

	if len(got) != 3 {
		t.Fatalf("attachments = %+v", got)
	}
	for _, att := range got[:2] {
		if att.Content != "" || att.LocalPath != "" || att.SkipReason == "" {
			t.Errorf("%s: a file outside the folder must be skipped with a reason, got %+v", att.Name, att)
		}
	}
	if got[2].Content == "" {
		t.Errorf("a link that stays inside is still read, got %+v", got[2])
	}
}
