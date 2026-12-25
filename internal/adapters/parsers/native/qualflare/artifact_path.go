package qualflare

import "qualflare-cli/internal/adapters/reportdir"

// resolveArtifactPath makes a report-relative artifact path absolute against
// the directory the report file itself came from, and refuses one that leads
// out of that directory.
//
// sourceDir is empty when Parse was called with a bare io.Reader (tests, and
// the non-ParsePath entry point), in which case the path is left exactly as
// written.
func resolveArtifactPath(rel, sourceDir string) (string, error) {
	if sourceDir == "" {
		return rel, nil
	}
	return reportdir.Resolve(rel, sourceDir)
}
