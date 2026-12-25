// Package reportdir keeps the files `qf collect` reads for a report inside the
// folder that report came from.
package reportdir

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// ErrOutside is why a file that leads out of its folder is not read.
var ErrOutside = errors.New("it is outside the report's folder")

// Resolve joins a report-relative path to dir, the folder the report came from,
// and refuses one that leads out of that folder: a report may only name files
// that travel with it.
func Resolve(rel, dir string) (string, error) {
	// IsLocal also rejects absolute paths and, on Windows, drive letters, UNC
	// paths and device names.
	if !filepath.IsLocal(rel) {
		return "", ErrOutside
	}

	// Only what is below the report's folder is inspected: how the folder
	// itself was reached is the user's own choice.
	current := dir
	for _, name := range strings.Split(filepath.Clean(rel), string(filepath.Separator)) {
		current = filepath.Join(current, name)
		info, err := os.Lstat(current)
		if err != nil {
			break // not there: the upload reports that itself
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			if !staysInside(current, dir) {
				return "", ErrOutside
			}
		case info.Mode()&os.ModeIrregular != 0:
			// A Windows junction, which EvalSymlinks does not follow. Other
			// irregular files, such as cloud placeholders, are not links.
			if _, err := os.Readlink(current); err == nil {
				return "", ErrOutside
			}
		}
	}
	return filepath.Join(dir, rel), nil //nolint:nilerr // a missing file is reported by the upload
}

// staysInside reports whether the link resolves to somewhere within dir. A link
// that cannot be followed does not.
func staysInside(link, dir string) bool {
	target, err := filepath.EvalSymlinks(link)
	if err != nil {
		return false
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	within, err := filepath.Rel(root, target)
	return err == nil && filepath.IsLocal(within)
}
