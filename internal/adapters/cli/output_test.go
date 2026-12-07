package cli

import (
	"strings"
	"testing"
)

// fetchAndPrint has no raw-print fallback: a body that is not JSON is an error
// and nothing reaches stdout, so a script never parses an HTML page as data
// (CLI-015). The HTTP client already refuses such a body; this guards the
// printer on its own.
func TestFetchAndPrint_NotJSONIsError(t *testing.T) {
	c, api := newAPICLI(t)
	api.body = `<html>captive portal</html>`

	var err error
	out := captureStdout(t, func() { err = c.fetchAndPrint(apiV1+"/suites", nil) })
	if err == nil || !strings.Contains(err.Error(), "expected JSON") {
		t.Errorf("fetchAndPrint with a non-JSON body = %v, want an \"expected JSON\" error", err)
	}
	if out != "" {
		t.Errorf("stdout = %q, want nothing", out)
	}
}

func TestFetchAndPrint_IndentsJSON(t *testing.T) {
	c, api := newAPICLI(t)
	api.body = `{"items":[1]}`

	var err error
	out := captureStdout(t, func() { err = c.fetchAndPrint(apiV1+"/suites", nil) })
	if err != nil {
		t.Fatalf("fetchAndPrint = %v, want nil", err)
	}
	if want := "{\n  \"items\": [\n    1\n  ]\n}\n"; out != want {
		t.Errorf("stdout = %q, want %q", out, want)
	}
}
