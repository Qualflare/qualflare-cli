package main

import (
	"net/http"
	"strings"
	"testing"
)

// A read command that gets a 200 HTML page (a captive portal, a proxy login)
// exits 7, prints nothing to stdout and says on stderr that JSON was expected
// (CLI-015): the fault clears on retry, and a script must not parse the page.
func TestReadCommand_HTMLBodyExits7(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("<html>captive portal</html>"))
	})

	res := runQF(t, handler, nil, "launches", "list")

	if res.exit != exitTransient {
		t.Errorf("exit = %d, want %d; stderr: %s", res.exit, exitTransient, res.stderr)
	}
	if res.stdout != "" {
		t.Errorf("stdout = %q, want nothing", res.stdout)
	}
	if !strings.Contains(res.stderr, "expected JSON") {
		t.Errorf("stderr = %q, want it to contain %q", res.stderr, "expected JSON")
	}
}
