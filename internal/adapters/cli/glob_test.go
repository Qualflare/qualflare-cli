package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// TestExpandGlobs (BUG-28) covers the previously-nonexistent glob support: a
// pattern expands to its matches, a literal passes through, and a pattern that
// matches nothing is a loud error (not a silent empty upload).
func TestExpandGlobs(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a.xml", "b.xml"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Literal args pass through untouched.
	out, err := expandGlobs([]string{"literal.xml", "other.json"})
	if err != nil || len(out) != 2 || out[0] != "literal.xml" {
		t.Fatalf("literal passthrough failed: %v %v", out, err)
	}

	// A glob expands to its matches.
	out, err = expandGlobs([]string{filepath.Join(dir, "*.xml")})
	if err != nil {
		t.Fatalf("glob expand errored: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("glob matched %d files, want 2: %v", len(out), out)
	}

	// A pattern that matches nothing is an error.
	if _, err := expandGlobs([]string{filepath.Join(dir, "*.json")}); err == nil {
		t.Fatal("a glob matching nothing must error")
	}
}

func TestExpandDirectories(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"shard-0.json", "shard-1.json"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A non-JSON file in the same directory must NOT be picked up.
	if err := os.WriteFile(filepath.Join(dir, "clip.mp4"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	out, err := expandDirectories([]string{dir})
	if err != nil {
		t.Fatalf("expandDirectories errored: %v", err)
	}
	if len(out) != 2 {
		t.Fatalf("expected 2 JSON files, got %d: %v", len(out), out)
	}

	// A literal file argument passes through untouched.
	filePath := filepath.Join(dir, "shard-0.json")
	out, err = expandDirectories([]string{filePath})
	if err != nil || len(out) != 1 || out[0] != filePath {
		t.Fatalf("literal file passthrough failed: %v %v", out, err)
	}

	// An empty directory is a loud error, not a silent empty collect.
	emptyDir := t.TempDir()
	if _, err := expandDirectories([]string{emptyDir}); err == nil {
		t.Fatal("an empty directory must error")
	}
}

// An allure-results directory is ONE input: retries span files, so it must reach
// the Allure parser whole instead of being split into its *.json files.
func TestExpandDirectories_KeepsAllureResultsWhole(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a-result.json", "b-result.json", "c-container.json", "executor.json"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	out, err := expandDirectories([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 || out[0] != dir {
		t.Fatalf("expected the directory itself, got %v", out)
	}
}

// An .xcresult is a folder that is ONE input. It holds no .json reports, so
// expanding it refused every bundle before the XCTest parser saw it (QF-206).
func TestExpandDirectories_KeepsResultBundlesWhole(t *testing.T) {
	bundle := filepath.Join(t.TempDir(), "TestResults.xcresult")
	if err := os.Mkdir(bundle, 0o755); err != nil {
		t.Fatal(err)
	}
	// Shell completion adds the trailing slash.
	for _, arg := range []string{bundle, bundle + string(filepath.Separator)} {
		out, err := expandDirectories([]string{arg})
		if err != nil {
			t.Fatalf("%s: %v", arg, err)
		}
		if len(out) != 1 || out[0] != arg {
			t.Errorf("%s: got %v, want the bundle itself", arg, out)
		}
	}
}
