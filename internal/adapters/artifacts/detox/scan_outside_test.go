package detox

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAttachmentsInDoesNotOfferLinksOutOfTheArtifactsFolder(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "run", "test")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "elsewhere.png")
	for _, f := range []string{outside, filepath.Join(dir, "own.png")} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.png")); err != nil {
		t.Skipf("cannot create a symbolic link here: %v", err)
	}

	got, err := attachmentsIn(dir, 1)
	if err != nil {
		t.Fatal(err)
	}

	if len(got) != 2 {
		t.Fatalf("attachments = %+v", got)
	}
	link, own := got[0], got[1]
	if link.LocalPath != "" || link.SkipReason == "" {
		t.Errorf("a file outside the folder must be skipped with a reason, got %+v", link)
	}
	if own.LocalPath == "" || own.SkipReason != "" {
		t.Errorf("the folder's own file is still offered, got %+v", own)
	}
}
