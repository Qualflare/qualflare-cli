package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qualflare-cli/internal/auth"
)

// These tests pin the contract that other programs parse: Tern (qualflare-tern)
// and the qualflare-ai skills read qf's exit code, its stderr lines and the JSON
// a read command prints. A change that fails here breaks one of them, so it
// needs a release note and a change in those repos, not just a test update.
//
// The fixtures in testdata/contract follow the api-service response structs
// (public/api/responses/paging.go, overview.go, launch_failure.go). Other repos copy them into
// their own tests; TestContract_FixtureShapes keeps their shape honest.

const contractDir = "testdata/contract"

// stderrLines splits stderr into its lines, without the trailing empty one.
func stderrLines(stderr string) []string {
	return strings.Split(strings.TrimRight(stderr, "\n"), "\n")
}

// indexOfLine returns the index of the first line matching re, or -1.
func indexOfLine(lines []string, re *regexp.Regexp) int {
	for i, line := range lines {
		if re.MatchString(line) {
			return i
		}
	}
	return -1
}

// writeScreenshotReport writes a qualflare-json report whose one case carries
// an inline screenshot, so a collect asks for one upload slot.
func writeScreenshotReport(t *testing.T) string {
	t.Helper()
	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nnot really an image"))
	report := fmt.Sprintf(`{
		"framework": "playwright",
		"metadata": {},
		"suites": [{
			"name": "spec", "duration": 1000000,
			"cases": [{
				"id": "c1", "name": "shows the page", "status": "passed", "duration": 1000000,
				"attachments": [{"name": "shot.png", "mimeType": "image/png", "content": %q}]
			}]
		}]
	}`, png)
	path := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(path, []byte(report), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestContract_CollectOutputLines(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		res := runQF(t, created(`{"seq":1}`), nil, collectArgs(t)...)
		if res.exit != exitOK {
			t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
		}
		lines := stderrLines(res.stderr)
		processing := indexOfLine(lines, regexp.MustCompile(`^Processing 1 test result file\(s\)\.\.\.$`))
		ok := indexOfLine(lines, regexp.MustCompile(`^OK Test results collected successfully`))
		if processing < 0 || ok < 0 || processing > ok {
			t.Errorf("want the Processing line, then the OK line; stderr:\n%s", res.stderr)
		}
		if res.stdout != "" {
			t.Errorf("stdout = %q, want nothing", res.stdout)
		}
	})

	t.Run("validate invalid", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "results.xml")
		if err := os.WriteFile(path, []byte("<testsuite"), 0o600); err != nil {
			t.Fatal(err)
		}
		res := runQFWith(t, runOpts{args: []string{"validate", path, "--format", "junit"}})
		if res.exit != exitGeneric {
			t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitGeneric, res.stderr)
		}
		if indexOfLine(stderrLines(res.stderr), regexp.MustCompile(`^ERR .*: invalid - `)) < 0 {
			t.Errorf("stderr lacks an `ERR <path>: invalid - ` line:\n%s", res.stderr)
		}
	})

	t.Run("validate valid", func(t *testing.T) {
		res := runQFWith(t, runOpts{args: []string{"validate", writeReports(t, "results.xml")[0]}})
		if res.exit != exitOK {
			t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
		}
		if indexOfLine(stderrLines(res.stderr), regexp.MustCompile(`^OK .*: valid \(junit, \d+ tests\)$`)) < 0 {
			t.Errorf("stderr lacks an `OK <path>: valid (junit, N tests)` line:\n%s", res.stderr)
		}
	})

	t.Run("plan limit warning", func(t *testing.T) {
		res := runQF(t, refuseCollect(http.StatusPaymentRequired, monthlyLimitBody), nil,
			collectArgs(t, "--warn-on-plan-limit")...)
		if res.exit != exitOK {
			t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
		}
		if indexOfLine(stderrLines(res.stderr), regexp.MustCompile(`^warning: .*`+notUploadedMarker)) < 0 {
			t.Errorf("the plan-limit line must start with `warning: `; stderr:\n%s", res.stderr)
		}
	})

	t.Run("storage full warning", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/api/v1/attachments/upload-url", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"code":"quota.storage_exceeded","message":"Storage is full."}`))
		})
		mux.Handle(collectPath, created(`{"seq":1}`))

		res := runQF(t, mux, nil, "collect", writeScreenshotReport(t), "--format", "qualflare-json")
		if res.uploadURLs != 1 {
			t.Fatalf("asked for %d upload URLs, want 1; stderr:\n%s", res.uploadURLs, res.stderr)
		}
		if res.exit != exitOK {
			t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
		}
		if indexOfLine(stderrLines(res.stderr), regexp.MustCompile(`^warning: storage is full: `)) < 0 {
			t.Errorf("the storage-full line must start with `warning: `; stderr:\n%s", res.stderr)
		}
	})
}

// contractCommands are the two kinds of command whose exit code callers act
// on: an upload, and a read that prints JSON.
var contractCommands = []struct {
	name string
	args func(t *testing.T) []string
}{
	{"collect", func(t *testing.T) []string { return append([]string{"demo"}, collectArgs(t)...) }},
	{"launches list", func(*testing.T) []string { return []string{"demo", "launches", "list"} }},
}

// answer replies to every request with one status and a small JSON body.
func answer(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status < 300 {
			_, _ = w.Write([]byte(`{"seq":1}`))
			return
		}
		_, _ = fmt.Fprintf(w, `{"code":"contract.status","message":"status %d"}`, status)
	}
}

// slowAnswer answers well after a 50ms deadline, or when the client gives up.
var slowAnswer = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
	select {
	case <-time.After(300 * time.Millisecond):
	case <-r.Context().Done():
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"seq":1}`))
})

// cutOffAnswer promises a longer body than it sends, so the client reads an
// answer cut off mid-body: the server closes the connection when the handler
// returns short of the Content-Length.
var cutOffAnswer = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", "100")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"items":[`))
})

// wantDeadlineExit fails unless the run ended on its deadline with exit 7.
func wantDeadlineExit(t *testing.T, res qfResult) {
	t.Helper()
	if res.exit != exitTransient {
		t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitTransient, res.stderr)
	}
	if !strings.Contains(res.stderr, "context deadline exceeded") {
		t.Errorf("stderr does not name the deadline:\n%s", res.stderr)
	}
}

func TestContract_ExitCodes(t *testing.T) {
	statuses := []struct {
		status int
		want   int
	}{
		{http.StatusOK, exitOK},
		{http.StatusUnauthorized, exitAuth},
		{http.StatusPaymentRequired, exitForbidden},
		{http.StatusForbidden, exitForbidden},
		{http.StatusNotFound, exitNotFound},
		{http.StatusTooManyRequests, exitTransient},
		{http.StatusServiceUnavailable, exitTransient},
		{http.StatusBadRequest, exitGeneric},
	}

	for _, cmd := range contractCommands {
		t.Run(cmd.name, func(t *testing.T) {
			for _, tt := range statuses {
				t.Run(strconv.Itoa(tt.status), func(t *testing.T) {
					res := runQFWith(t, runOpts{handler: answer(tt.status), args: cmd.args(t), saveDemoToken: true})
					if res.exit != tt.want {
						t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, tt.want, res.stderr)
					}
				})
			}

			t.Run("closed port", func(t *testing.T) {
				res := runQFWith(t, runOpts{args: cmd.args(t), saveDemoToken: true})
				if res.exit != exitTransient {
					t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitTransient, res.stderr)
				}
			})

			t.Run("stored sign-in for another issuer", func(t *testing.T) {
				var issuerHits int32
				issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					atomic.AddInt32(&issuerHits, 1)
					w.WriteHeader(http.StatusInternalServerError)
				}))
				t.Cleanup(issuer.Close)
				rec := newRecorder(http.StatusOK, `{"seq":1}`)

				res := runQFWith(t, runOpts{
					handler: rec,
					args:    cmd.args(t),
					seed: func(_ *testing.T, s *auth.Store) {
						s.SetOAuth("demo", auth.Identifier{
							AccessToken:  "at-stored",
							RefreshToken: "rt-stored",
							ExpiresAt:    time.Now().Add(time.Hour),
							Issuer:       issuer.URL, // not QF_API_URL's origin
						})
					},
				})
				if res.exit != exitAuth {
					t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitAuth, res.stderr)
				}
				wantNoRequest(t, rec)
				if n := atomic.LoadInt32(&issuerHits); n != 0 {
					t.Errorf("issuer received %d requests, want 0", n)
				}
			})
		})
	}

	// The connection drops mid-answer. A cut-off server answer is temporary,
	// unlike a cut-off report file: the read fails as an answer that is not
	// JSON, with nothing on stdout.
	t.Run("launches list answer cut off", func(t *testing.T) {
		res := runQF(t, cutOffAnswer, nil, "launches", "list")
		if res.exit != exitTransient {
			t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitTransient, res.stderr)
		}
		if !strings.Contains(res.stderr, "expected JSON") {
			t.Errorf("stderr does not name the cut-off answer:\n%s", res.stderr)
		}
		if res.stdout != "" {
			t.Errorf("stdout = %q, want nothing", res.stdout)
		}
	})

	// Only collect has --timeout; a read command takes the same deadline from
	// QF_TIMEOUT.
	t.Run("collect deadline", func(t *testing.T) {
		res := runQF(t, slowAnswer, nil, collectArgs(t, "--timeout", "50ms")...)
		wantDeadlineExit(t, res)
	})
	t.Run("launches list deadline", func(t *testing.T) {
		res := runQF(t, slowAnswer, map[string]string{"QF_TIMEOUT": "50ms"}, "launches", "list")
		wantDeadlineExit(t, res)
	})
}

// An expired OAuth sign-in is refreshed before the command runs, and every
// refresh discovers the issuer's metadata first. An auth server that cannot
// answer (429, a 5xx, a captive portal's page) exits 7 like the same answer
// from the API, after that one request, so Tern and the skills retry later
// instead of asking for a new sign-in.
func TestContract_AuthServerOutageDuringRefreshExits7(t *testing.T) {
	outages := []struct {
		name        string
		status      int
		contentType string
		body        string
	}{
		{"503", http.StatusServiceUnavailable, "application/json", `{"code":"common.unavailable","message":"down"}`},
		{"429", http.StatusTooManyRequests, "application/json", `{"code":"common.rate_limited","message":"slow down"}`},
		{"captive portal", http.StatusOK, "text/html", "<html>captive portal</html>"},
	}
	for _, cmd := range contractCommands {
		for _, outage := range outages {
			t.Run(cmd.name+", "+outage.name, func(t *testing.T) {
				var mu sync.Mutex
				var paths []string
				stub := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					paths = append(paths, r.URL.Path)
					mu.Unlock()
					w.Header().Set("Content-Type", outage.contentType)
					w.WriteHeader(outage.status)
					_, _ = w.Write([]byte(outage.body))
				})
				res := runQFWith(t, runOpts{
					handler: stub,
					args:    cmd.args(t),
					seed: func(_ *testing.T, s *auth.Store) {
						s.SetOAuth("demo", auth.Identifier{
							AccessToken:  "at-stored",
							RefreshToken: "rt-stored",
							ExpiresAt:    time.Now().Add(-time.Minute), // expired: refreshed first
							Issuer:       os.Getenv("QF_API_URL"),      // the stub, as the API's origin
						})
					},
				})
				if res.exit != exitTransient {
					t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitTransient, res.stderr)
				}
				if !strings.Contains(res.stderr, `refresh the sign-in for "demo"`) {
					t.Errorf("stderr does not name the refresh:\n%s", res.stderr)
				}
				if res.stdout != "" {
					t.Errorf("stdout = %q, want nothing", res.stdout)
				}
				mu.Lock()
				defer mu.Unlock()
				if len(paths) != 1 || paths[0] != "/.well-known/oauth-authorization-server" {
					t.Errorf("requests = %v, want only the metadata request", paths)
				}
			})
		}
	}
}

// truncatedReports are JSON reports cut off mid-value, as a runner killed while
// writing leaves them. Their parsers decode with json.Decoder, which reports
// the cut as io.ErrUnexpectedEOF: the error a cut-off server answer gives too.
var truncatedReports = map[string]string{
	"jest":       `{"numTotalTests":1,"testResults":[{"name":"a.test.js","assertionResults":[{"status":"pass`,
	"mocha":      `{"stats":{"tests":1,"passes":1},"tests":[{"title":"works","fullTitle":"wor`,
	"playwright": `{"config":{},"suites":[{"title":"a.spec.ts","specs":[{"title":"wor`,
}

// A report file that cannot be parsed is a bad file: exit 1 and nothing sent,
// a dry run included, whatever the parser's error wraps. Trying again cannot
// fix the file, so it must not exit 7 like a cut-off server answer.
func TestContract_BadReportExitsGeneric(t *testing.T) {
	modes := []struct {
		name  string
		extra []string
	}{
		{"collect", nil},
		{"collect --dry-run", []string{"--dry-run"}},
		{"collect --dry-run --output json", []string{"--dry-run", "--output", "json"}},
	}
	for format, content := range truncatedReports {
		for _, mode := range modes {
			t.Run(format+" truncated, "+mode.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), format+"-results.json")
				if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				args := append([]string{"collect", path, "--format", format}, mode.extra...)
				res := runQF(t, created(`{"seq":1}`), nil, args...)
				if res.exit != exitGeneric {
					t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitGeneric, res.stderr)
				}
				if !strings.Contains(res.stderr, "unexpected EOF") {
					t.Errorf("stderr does not name the cut-off file:\n%s", res.stderr)
				}
				if res.collects != 0 {
					t.Errorf("sent %d reports, want 0", res.collects)
				}
				if res.stdout != "" {
					t.Errorf("stdout = %q, want nothing", res.stdout)
				}
			})
		}
		t.Run(format+" truncated, validate", func(t *testing.T) {
			path := filepath.Join(t.TempDir(), format+"-results.json")
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			res := runQFWith(t, runOpts{args: []string{"validate", path, "--format", format}})
			if res.exit != exitGeneric {
				t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitGeneric, res.stderr)
			}
			if indexOfLine(stderrLines(res.stderr), regexp.MustCompile(`^ERR .*: invalid - .*unexpected EOF`)) < 0 {
				t.Errorf("stderr lacks an `ERR <path>: invalid - ` line naming the cut:\n%s", res.stderr)
			}
		})
	}

	// A report the CLI may not read fails the same way: the open error is a
	// syscall.Errno, which has net.Error's methods without being one.
	t.Run("unreadable report", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("file modes do not deny reads on Windows")
		}
		if os.Geteuid() == 0 {
			t.Skip("root reads a file whatever its mode")
		}
		path := writeReports(t, "results.xml")[0]
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		res := runQF(t, created(`{"seq":1}`), nil, "collect", path, "--format", "junit")
		if res.exit != exitGeneric {
			t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitGeneric, res.stderr)
		}
		if !strings.Contains(res.stderr, "permission denied") {
			t.Errorf("stderr does not name the refused read:\n%s", res.stderr)
		}
		if res.collects != 0 {
			t.Errorf("sent %d reports, want 0", res.collects)
		}
	})

	// The same errno from a directory a flag names is a bad flag, not a network
	// failure.
	t.Run("unreadable --artifacts-dir", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("file modes do not deny reads on Windows")
		}
		if os.Geteuid() == 0 {
			t.Skip("root reads a directory whatever its mode")
		}
		dir := t.TempDir()
		report := filepath.Join(dir, "jest-results.json")
		jest := `{"numTotalTests":1,"numPassedTests":1,"testResults":[{"name":"a.test.js","status":"passed",` +
			`"assertionResults":[{"fullName":"works","status":"passed","title":"works"}]}]}`
		if err := os.WriteFile(report, []byte(jest), 0o600); err != nil {
			t.Fatal(err)
		}
		artifacts := filepath.Join(dir, "artifacts")
		if err := os.Mkdir(artifacts, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(artifacts, 0o700) })

		for _, extra := range [][]string{nil, {"--dry-run"}} {
			args := append([]string{"collect", report, "--format", "jest", "--artifacts-dir", artifacts}, extra...)
			res := runQF(t, created(`{"seq":1}`), nil, args...)
			if res.exit != exitGeneric {
				t.Errorf("%v: exit = %d, want %d; stderr:\n%s", extra, res.exit, exitGeneric, res.stderr)
			}
			if !strings.Contains(res.stderr, "permission denied") {
				t.Errorf("%v: stderr does not name the refused read:\n%s", extra, res.stderr)
			}
			if res.collects != 0 {
				t.Errorf("%v: sent %d reports, want 0", extra, res.collects)
			}
		}
	})
}

// readFixture returns a contract fixture's bytes.
func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(contractDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// decodeJSON decodes data into generic values, failing the test on bad JSON.
func decodeJSON(t *testing.T, what string, data []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatalf("%s is not JSON: %v\n%s", what, err, data)
	}
	return v
}

// fixtureServer serves each fixture at its path and records the requests.
type fixtureServer struct {
	fixtures map[string][]byte // path -> body

	mu      sync.Mutex
	paths   []string
	queries []string
}

func (f *fixtureServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.paths = append(f.paths, r.URL.Path)
	f.queries = append(f.queries, r.URL.RawQuery)
	f.mu.Unlock()
	body, ok := f.fixtures[r.URL.Path]
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

// TestContract_TernArgv runs each command line Tern and the qualflare-ai skills
// issue and checks the request it becomes and that stdout is the served JSON,
// unchanged.
func TestContract_TernArgv(t *testing.T) {
	cases := []struct {
		args    []string
		path    string
		query   string
		fixture string
	}{
		{[]string{"clusters", "list", "--sort-by", "lastSeenAt", "--sort-desc"}, "/api/v1/clusters", "sortBy=lastSeenAt&sortDir=true", "clusters-list.json"},
		{[]string{"launches", "list"}, "/api/v1/launches", "", "launches-list.json"},
		{[]string{"launches", "list", "--page", "2"}, "/api/v1/launches", "page=2", "launches-list.json"},
		{[]string{"overview", "--days", "28"}, "/api/v1/overview", "days=28", "overview.json"},
		{[]string{"launch", "failures", "42"}, "/api/v1/launch/42/failures", "", "launch-failures.json"},
		{[]string{"launch", "failures", "42", "--page", "2"}, "/api/v1/launch/42/failures", "page=2", "launch-failures.json"},
	}
	for _, tt := range cases {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			body := readFixture(t, tt.fixture)
			srv := &fixtureServer{fixtures: map[string][]byte{tt.path: body}}

			res := runQF(t, srv, nil, tt.args...)
			if res.exit != exitOK {
				t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
			}
			srv.mu.Lock()
			paths, queries := srv.paths, srv.queries
			srv.mu.Unlock()
			if len(paths) != 1 || paths[0] != tt.path || queries[0] != tt.query {
				t.Errorf("requests = %v ? %q, want one %s ? %q", paths, queries, tt.path, tt.query)
			}
			got := decodeJSON(t, "stdout", []byte(res.stdout))
			if want := decodeJSON(t, tt.fixture, body); !reflect.DeepEqual(got, want) {
				t.Errorf("stdout is not the served %s:\n%s", tt.fixture, res.stdout)
			}
		})
	}
}

// keysOf returns an object's keys, sorted.
func keysOf(t *testing.T, what string, v any) []string {
	t.Helper()
	obj, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("%s is %T, want an object", what, v)
	}
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// wantKeys fails unless v is an object with exactly the keys want.
func wantKeys(t *testing.T, what string, v any, want ...string) {
	t.Helper()
	sorted := append([]string(nil), want...)
	sort.Strings(sorted)
	if got := keysOf(t, what, v); !reflect.DeepEqual(got, sorted) {
		t.Errorf("%s keys = %v, want %v", what, got, sorted)
	}
}

// wantArray returns v as an array, failing the test if it is not one.
func wantArray(t *testing.T, what string, v any) []any {
	t.Helper()
	arr, ok := v.([]any)
	if !ok {
		t.Fatalf("%s is %T, want an array", what, v)
	}
	return arr
}

// wantNumberOrNull fails unless v is a JSON number or null.
func wantNumberOrNull(t *testing.T, what string, v any) {
	t.Helper()
	if _, ok := v.(float64); !ok && v != nil {
		t.Errorf("%s is %T (%v), want a number or null", what, v, v)
	}
}

var isoDay = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// TestContract_FixtureShapes checks the fixtures against the api-service
// response shapes Tern decodes. A fixture edit that would break Tern fails here.
func TestContract_FixtureShapes(t *testing.T) {
	for _, name := range []string{"launches-list.json", "clusters-list.json", "launch-failures.json"} {
		t.Run(name, func(t *testing.T) {
			doc := decodeJSON(t, name, readFixture(t, name))
			wantKeys(t, name, doc, "items", "paging")
			obj := doc.(map[string]any)
			if len(wantArray(t, name+" items", obj["items"])) == 0 {
				t.Errorf("%s items is empty; a consumer test needs at least one", name)
			}
			wantKeys(t, name+" paging", obj["paging"], "page", "pages", "perPage", "totalItems")
		})
	}

	// file and line are absent when the report recorded none, so the fixture
	// holds one failure with them and one without.
	t.Run("launch-failures.json items", func(t *testing.T) {
		doc := decodeJSON(t, "launch-failures.json", readFixture(t, "launch-failures.json"))
		items := wantArray(t, "items", doc.(map[string]any)["items"])
		if len(items) != 2 {
			t.Fatalf("got %d items, want 2", len(items))
		}
		always := []string{"caseSeq", "caseRunSeq", "suiteName", "caseName", "tags", "status",
			"isFlaky", "retryCount", "error", "errorTruncated"}
		wantKeys(t, "items[0]", items[0], append([]string{"file", "line"}, always...)...)
		wantKeys(t, "items[1]", items[1], always...)
	})

	t.Run("overview.json", func(t *testing.T) {
		doc := decodeJSON(t, "overview.json", readFixture(t, "overview.json"))
		wantKeys(t, "overview", doc, "window", "buckets", "kpis", "warnings", "dataThrough")
		obj := doc.(map[string]any)

		wantKeys(t, "window", obj["window"], "from", "to", "days")
		window := obj["window"].(map[string]any)
		for _, k := range []string{"from", "to"} {
			if s, _ := window[k].(string); !isoDay.MatchString(s) {
				t.Errorf("window.%s = %v, want YYYY-MM-DD", k, window[k])
			}
		}
		if _, ok := window["days"].(float64); !ok {
			t.Errorf("window.days = %v, want a number", window["days"])
		}

		buckets := wantArray(t, "buckets", obj["buckets"])
		for i, b := range buckets {
			if s, _ := b.(string); !isoDay.MatchString(s) {
				t.Errorf("buckets[%d] = %v, want YYYY-MM-DD", i, b)
			}
		}
		for i, w := range wantArray(t, "warnings", obj["warnings"]) {
			if _, ok := w.(string); !ok {
				t.Errorf("warnings[%d] is %T, want a string", i, w)
			}
		}
		if dt := obj["dataThrough"]; dt != nil {
			s, _ := dt.(string)
			if _, err := time.Parse(time.RFC3339, s); err != nil {
				t.Errorf("dataThrough = %v, want an RFC 3339 time or null", dt)
			}
		}

		kpis := wantArray(t, "kpis", obj["kpis"])
		keys := make([]string, 0, len(kpis))
		for i, k := range kpis {
			what := fmt.Sprintf("kpis[%d]", i)
			wantKeys(t, what, k, "key", "label", "unit", "latest", "previous", "percentChange", "trend", "target", "values")
			kpi := k.(map[string]any)
			key, _ := kpi["key"].(string)
			keys = append(keys, key)
			for _, f := range []string{"latest", "previous", "percentChange", "target"} {
				wantNumberOrNull(t, what+"."+f, kpi[f])
			}
			values := wantArray(t, what+".values", kpi["values"])
			for j, v := range values {
				wantNumberOrNull(t, fmt.Sprintf("%s.values[%d]", what, j), v)
			}
			if len(values) != len(buckets) {
				t.Errorf("%s has %d values for %d buckets", what, len(values), len(buckets))
			}
		}
		sort.Strings(keys)
		want := []string{"automationRate", "defectsOpened", "flakeRate", "launchP90", "launches", "successRate"}
		if !reflect.DeepEqual(keys, want) {
			t.Errorf("kpi keys = %v, want %v", keys, want)
		}
	})
}
