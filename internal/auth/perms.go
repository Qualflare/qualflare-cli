package auth

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
)

// Seams for tests: the platform, the chmod call, and the guard that keeps the
// permission message to one per process (Load runs again under the lock during
// a refresh).
var (
	permGOOS   = runtime.GOOS
	chmodFn    = os.Chmod
	permWarned atomic.Bool
)

// tightenPermissions restricts a group/world-accessible credentials file to
// 0600 and its directory to 0700 (SEC-05). It never fails, since failing would
// lock the user out: a file it cannot fix gets a warning instead. Windows has
// no Unix permission bits (Go reports every file as 0666 there), so it does
// nothing.
func tightenPermissions(path string) {
	if permGOOS == "windows" {
		return
	}
	if mode, loose := looseMode(path); loose {
		if err := chmodFn(path, fileMode); err != nil {
			permMessage("warning: %s is group/world-accessible (mode %04o); run `chmod 600 %s` to protect your API token\n", path, mode, path)
		} else {
			permMessage("note: restricted %s to %04o (it was group/world-accessible)\n", path, fileMode)
		}
	}
	dir := filepath.Dir(path)
	if mode, loose := looseMode(dir); loose {
		if err := chmodFn(dir, dirMode); err != nil {
			permMessage("warning: %s is group/world-accessible (mode %04o); run `chmod 700 %s` to protect your API token\n", dir, mode, dir)
		}
	}
}

// looseMode returns path's permission bits and whether any group or world bit
// is set. A path it cannot stat counts as not loose.
func looseMode(path string) (os.FileMode, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, false
	}
	return info.Mode().Perm(), info.Mode().Perm()&0o077 != 0
}

// permMessage prints to stderr unless a permission message was already
// printed in this process.
func permMessage(format string, args ...any) {
	if permWarned.CompareAndSwap(false, true) {
		fmt.Fprintf(os.Stderr, format, args...)
	}
}
