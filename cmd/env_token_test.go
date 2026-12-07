package main

import (
	"bytes"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"qualflare-cli/internal/auth"
)

// QF_TOKEN is env-only (D9): with it set, `qf <id> <command>` works for any
// valid identifier, with or without a saved entry, and the token is held in
// memory only.

const (
	envToken     = "qfp_env"
	envBearer    = "Bearer " + envToken
	envWarnStart = "warning: QF_TOKEN is being sent to "
)

// apiRecorder answers every request with one status and body and records each
// request's path and Authorization header.
type apiRecorder struct {
	status int
	body   string

	mu    sync.Mutex
	paths []string
	auths []string
}

func newRecorder(status int, body string) *apiRecorder {
	return &apiRecorder{status: status, body: body}
}

func (a *apiRecorder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	a.paths = append(a.paths, r.URL.Path)
	a.auths = append(a.auths, r.Header.Get("Authorization"))
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(a.status)
	_, _ = w.Write([]byte(a.body))
}

func (a *apiRecorder) seen() (paths, auths []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.paths...), append([]string(nil), a.auths...)
}

// wantOnlyBearer fails unless at least one request arrived and every one
// carried want.
func wantOnlyBearer(t *testing.T, rec *apiRecorder, want string) {
	t.Helper()
	_, auths := rec.seen()
	if len(auths) == 0 {
		t.Fatal("no request reached the API")
	}
	for _, got := range auths {
		if got != want {
			t.Errorf("Authorization = %q, want %q", got, want)
		}
	}
}

func wantNoRequest(t *testing.T, rec *apiRecorder) {
	t.Helper()
	if paths, _ := rec.seen(); len(paths) != 0 {
		t.Errorf("requests reached the API: %v", paths)
	}
}

func acceptCollect() *apiRecorder { return newRecorder(http.StatusCreated, `{"seq":1}`) }

// envCollectArgs is `qf ci collect r.xml --format junit`: "ci" is only the
// label QF_TOKEN runs under, never a saved identifier.
func envCollectArgs(t *testing.T) []string {
	t.Helper()
	return []string{"ci", "collect", writeReports(t, "r.xml")[0], "--format", "junit"}
}

func TestEnvToken_CollectWithoutStore(t *testing.T) {
	rec := acceptCollect()
	res := runQFWith(t, runOpts{
		handler: rec,
		env:     map[string]string{"QF_TOKEN": envToken},
		args:    envCollectArgs(t),
	})

	if res.exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
	}
	if res.collects != 1 {
		t.Errorf("sent %d reports, want 1", res.collects)
	}
	wantOnlyBearer(t, rec, envBearer)

	storePath, err := auth.DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(storePath); !os.IsNotExist(err) {
		t.Errorf("%s exists after an env-token run (stat err %v); nothing may be written", storePath, err)
	}
	// D9: the token is never written to disk, anywhere under the run's home.
	err = filepath.WalkDir(os.Getenv("HOME"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte(envToken)) {
			t.Errorf("%s contains the QF_TOKEN value", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestEnvToken_TrimsWhitespace(t *testing.T) {
	t.Run("trailing newline", func(t *testing.T) {
		rec := acceptCollect()
		res := runQFWith(t, runOpts{
			handler: rec,
			env:     map[string]string{"QF_TOKEN": envToken + "\n"},
			args:    envCollectArgs(t),
		})
		if res.exit != exitOK {
			t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
		}
		wantOnlyBearer(t, rec, envBearer)
	})

	t.Run("blank counts as unset", func(t *testing.T) {
		rec := acceptCollect()
		res := runQFWith(t, runOpts{
			handler: rec,
			env:     map[string]string{"QF_TOKEN": "   "},
			args:    envCollectArgs(t),
		})
		if res.exit != exitGeneric {
			t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitGeneric, res.stderr)
		}
		if !strings.Contains(res.stderr, `no identifier "ci"`) {
			t.Errorf("stderr lacks the unknown-identifier error:\n%s", res.stderr)
		}
		wantNoRequest(t, rec)
	})
}

// The env token overrides a saved sign-in of the same name: no refresh, no
// issuer check, and no refresh-and-retry on a 401.
func TestEnvToken_WinsOverStoredOAuth(t *testing.T) {
	var issuerHits int32
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&issuerHits, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(issuer.Close)

	seed := func(_ *testing.T, s *auth.Store) {
		s.SetOAuth("demo", auth.Identifier{
			AccessToken:  "at-stored",
			RefreshToken: "rt-stored",
			ExpiresAt:    time.Now().Add(-time.Hour), // expired: a saved-entry run would refresh
			Issuer:       issuer.URL,                 // not the API's origin: a saved-entry run would refuse
		})
	}
	run := func(t *testing.T, rec *apiRecorder) qfResult {
		t.Helper()
		return runQFWith(t, runOpts{
			handler: rec,
			env:     map[string]string{"QF_TOKEN": envToken},
			args:    []string{"demo", "overview"},
			seed:    seed,
		})
	}

	t.Run("accepted", func(t *testing.T) {
		rec := newRecorder(http.StatusOK, `{}`)
		res := run(t, rec)
		if res.exit != exitOK {
			t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
		}
		wantOnlyBearer(t, rec, envBearer)
		if n := atomic.LoadInt32(&issuerHits); n != 0 {
			t.Errorf("issuer received %d requests, want 0", n)
		}
		// The saved OAuth sign-in is bypassed, and qf says so once on stderr.
		const notice = `warning: using QF_TOKEN from the environment instead of the saved sign-in for "demo"`
		if n := strings.Count(res.stderr, notice); n != 1 {
			t.Errorf("stderr has the override notice %d times, want 1:\n%s", n, res.stderr)
		}
		storePath, err := auth.DefaultPath()
		if err != nil {
			t.Fatal(err)
		}
		store, err := auth.Load(storePath)
		if err != nil {
			t.Fatal(err)
		}
		if e, _ := store.Entry("demo"); e.AccessToken != "at-stored" || e.RefreshToken != "rt-stored" {
			t.Errorf("saved entry changed: %+v", e)
		}
	})

	t.Run("rejected", func(t *testing.T) {
		rec := newRecorder(http.StatusUnauthorized, `{"code":"auth.invalid_token","message":"invalid or expired access token"}`)
		res := run(t, rec)
		if res.exit != exitAuth {
			t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitAuth, res.stderr)
		}
		if !strings.Contains(res.stderr, "QF_TOKEN was rejected") {
			t.Errorf("stderr lacks the QF_TOKEN hint:\n%s", res.stderr)
		}
		wantOnlyBearer(t, rec, envBearer)
		if paths, _ := rec.seen(); len(paths) != 1 {
			t.Errorf("API received %d requests, want 1 (no retry): %v", len(paths), paths)
		}
		if n := atomic.LoadInt32(&issuerHits); n != 0 {
			t.Errorf("issuer received %d requests, want 0 (no refresh)", n)
		}
	})
}

// `qf collect r.xml` with QF_TOKEN set must not register "collect" as an
// identifier: the second argument is not a command.
func TestEnvToken_CommandNameAsFirstArgIsNotAnIdentifier(t *testing.T) {
	rec := acceptCollect()
	res := runQFWith(t, runOpts{
		handler: rec,
		env:     map[string]string{"QF_TOKEN": envToken},
		args:    []string{"collect", writeReports(t, "r.xml")[0]},
	})
	if res.exit != exitGeneric {
		t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitGeneric, res.stderr)
	}
	for _, want := range []string{`no identifier "collect"`, "QF_TOKEN"} {
		if !strings.Contains(res.stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, res.stderr)
		}
	}
	if strings.Contains(res.stderr, "unknown command") {
		t.Errorf("stderr shows cobra's raw unknown-command error:\n%s", res.stderr)
	}
	wantNoRequest(t, rec)
}

func TestEnvToken_InvalidIdentifierStillUnknown(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"identifier fails validation", []string{"Bad_ID", "collect", "r.xml"}, `unknown command "Bad_ID"`},
		{"second argument is not a command", []string{"ci", "frobnicate"}, `no identifier "ci"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := acceptCollect()
			res := runQFWith(t, runOpts{
				handler: rec,
				env:     map[string]string{"QF_TOKEN": envToken},
				args:    tc.args,
			})
			if res.exit != exitGeneric {
				t.Errorf("exit = %d, want %d; stderr:\n%s", res.exit, exitGeneric, res.stderr)
			}
			if !strings.Contains(res.stderr, tc.want) {
				t.Errorf("stderr lacks %q:\n%s", tc.want, res.stderr)
			}
			wantNoRequest(t, rec)
		})
	}
}

func TestEnvToken_WarnsOnNonDefaultEndpoint(t *testing.T) {
	rec := newRecorder(http.StatusOK, `{}`)
	res := runQFWith(t, runOpts{
		handler: rec,
		env:     map[string]string{"QF_TOKEN": envToken},
		args:    []string{"ci", "overview"},
	})
	if res.exit != exitOK {
		t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
	}
	want := envWarnStart + res.apiURL + " (QF_API_URL is not the default endpoint)"
	var warnings []string
	for _, line := range strings.Split(res.stderr, "\n") {
		if strings.Contains(line, envWarnStart) {
			warnings = append(warnings, line)
		}
	}
	if len(warnings) != 1 || warnings[0] != want {
		t.Errorf("endpoint warnings = %q, want exactly [%q]", warnings, want)
	}
}

// The endpoint warning says QF_TOKEN "is being sent", so it prints only for a
// command that sends it: validate and collect --dry-run make no request, and a
// warning that fires when nothing is sent teaches users to ignore it.
func TestEnvToken_NoEndpointWarningWhenNothingIsSent(t *testing.T) {
	envWarnings := func(stderr string) int {
		n := 0
		for _, line := range strings.Split(stderr, "\n") {
			if strings.Contains(line, envWarnStart) {
				n++
			}
		}
		return n
	}
	cases := []struct {
		name  string
		args  func(t *testing.T) []string
		sends bool
	}{
		{"validate", func(t *testing.T) []string {
			return []string{"ci", "validate", writeReports(t, "r.xml")[0]}
		}, false},
		{"collect --dry-run", func(t *testing.T) []string {
			return append(envCollectArgs(t), "--dry-run")
		}, false},
		{"collect --dry-run --output json", func(t *testing.T) []string {
			return append(envCollectArgs(t), "--dry-run", "--output", "json")
		}, false},
		{"collect", envCollectArgs, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := acceptCollect()
			res := runQFWith(t, runOpts{
				handler: rec,
				env:     map[string]string{"QF_TOKEN": envToken},
				args:    tc.args(t),
			})
			if res.exit != exitOK {
				t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
			}
			if !tc.sends {
				wantNoRequest(t, rec)
				if n := envWarnings(res.stderr); n != 0 {
					t.Errorf("%d QF_TOKEN endpoint warnings, want none (nothing is sent); stderr:\n%s", n, res.stderr)
				}
				return
			}
			wantOnlyBearer(t, rec, envBearer)
			if n := envWarnings(res.stderr); n != 1 {
				t.Errorf("%d QF_TOKEN endpoint warnings, want 1; stderr:\n%s", n, res.stderr)
			}
		})
	}
}

func TestRunQFWith_FullArgvNoPrefix(t *testing.T) {
	t.Run("runQFWith runs the argv as given", func(t *testing.T) {
		res := runQFWith(t, runOpts{args: []string{"version"}})
		if res.exit != exitOK {
			t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
		}
		if strings.TrimSpace(res.stdout) == "" {
			t.Error("qf version printed nothing")
		}
	})

	t.Run("runQF prefixes demo", func(t *testing.T) {
		rec := newRecorder(http.StatusOK, `{}`)
		res := runQF(t, rec, nil, "overview")
		if res.exit != exitOK {
			t.Fatalf("exit = %d, want %d; stderr:\n%s", res.exit, exitOK, res.stderr)
		}
		wantOnlyBearer(t, rec, "Bearer qf_test_token")
		if paths, _ := rec.seen(); len(paths) != 1 || paths[0] != "/api/v1/overview" {
			t.Errorf("paths = %v, want [/api/v1/overview]", paths)
		}
	})
}
