package oauth

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

func metadataServer(t *testing.T, doc func(base string) map[string]any) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/oauth-authorization-server" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(doc(srv.URL))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func goodDoc(base string) map[string]any {
	return map[string]any{
		"issuer":                 base,
		"authorization_endpoint": "https://app.example.test/oauth/authorize",
		"token_endpoint":         base + "/oauth/token",
		"revocation_endpoint":    base + "/oauth/revoke",
		"authorization_response_iss_parameter_supported": true,
	}
}

func TestDiscover_Success(t *testing.T) {
	srv := metadataServer(t, goodDoc)
	for _, endpoint := range []string{srv.URL, srv.URL + "/"} {
		md, err := Discover(t.Context(), endpoint)
		if err != nil {
			t.Fatalf("Discover(%q): %v", endpoint, err)
		}
		want := Metadata{
			Issuer:                srv.URL,
			AuthorizationEndpoint: "https://app.example.test/oauth/authorize",
			TokenEndpoint:         srv.URL + "/oauth/token",
			RevocationEndpoint:    srv.URL + "/oauth/revoke",
		}
		if md != want {
			t.Fatalf("Discover = %+v, want %+v", md, want)
		}
	}
}

// A QF_API_URL typed in upper case still matches the issuer the server prints.
func TestDiscover_HostCaseInsensitive(t *testing.T) {
	srv := metadataServer(t, func(base string) map[string]any {
		return goodDoc(strings.Replace(base, "127.0.0.1", "localhost", 1))
	})
	endpoint := strings.Replace(srv.URL, "127.0.0.1", "LOCALHOST", 1)
	md, err := Discover(t.Context(), endpoint)
	if err != nil {
		t.Fatalf("Discover(%q): %v", endpoint, err)
	}
	if !strings.HasPrefix(md.Issuer, "http://localhost:") {
		t.Errorf("Issuer = %q", md.Issuer)
	}
}

func TestDiscover_NotFoundIsNoAuthServer(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	if _, err := Discover(t.Context(), srv.URL); !errors.Is(err, ErrNoAuthServer) {
		t.Fatalf("Discover = %v, want ErrNoAuthServer", err)
	}
}

func TestDiscover_MissingEndpointsIsNoAuthServer(t *testing.T) {
	for _, field := range []string{"authorization_endpoint", "token_endpoint"} {
		srv := metadataServer(t, func(base string) map[string]any {
			d := goodDoc(base)
			delete(d, field)
			return d
		})
		if _, err := Discover(t.Context(), srv.URL); !errors.Is(err, ErrNoAuthServer) {
			t.Errorf("without %s: Discover = %v, want ErrNoAuthServer", field, err)
		}
	}
}

func TestDiscover_Refusals(t *testing.T) {
	cases := map[string]func(base string) map[string]any{
		"issuer on another host": func(base string) map[string]any {
			d := goodDoc(base)
			d["issuer"] = "https://evil.example"
			return d
		},
		"missing issuer": func(base string) map[string]any {
			d := goodDoc(base)
			delete(d, "issuer")
			return d
		},
		"plaintext token endpoint": func(base string) map[string]any {
			d := goodDoc(base)
			d["token_endpoint"] = "http://evil.example/oauth/token"
			return d
		},
		"relative authorize endpoint": func(base string) map[string]any {
			d := goodDoc(base)
			d["authorization_endpoint"] = "/oauth/authorize"
			return d
		},
	}
	for name, doc := range cases {
		t.Run(name, func(t *testing.T) {
			srv := metadataServer(t, doc)
			_, err := Discover(t.Context(), srv.URL)
			if err == nil {
				t.Fatal("Discover = nil error, want a refusal")
			}
			if errors.Is(err, ErrNoAuthServer) {
				t.Fatalf("Discover = %v; a bad document must not fall back to token paste silently", err)
			}
		})
	}
}

// Metadata that names another issuer is an origin mismatch, which the CLI maps
// to exit 3.
func TestDiscover_IssuerMismatchIsOriginMismatch(t *testing.T) {
	srv := metadataServer(t, func(base string) map[string]any {
		d := goodDoc(base)
		d["issuer"] = "https://evil.example"
		return d
	})
	if _, err := Discover(t.Context(), srv.URL); !errors.Is(err, ErrOriginMismatch) {
		t.Errorf("Discover = %v, want an error that is ErrOriginMismatch", err)
	}
}

// The token endpoint receives the code, the PKCE verifier and the refresh
// token, so it must be on the issuer's origin.
func TestDiscover_RejectsForeignTokenEndpoint(t *testing.T) {
	srv := metadataServer(t, func(base string) map[string]any {
		d := goodDoc(base)
		d["token_endpoint"] = "https://evil.example/token"
		return d
	})
	_, err := Discover(t.Context(), srv.URL)
	if !errors.Is(err, ErrOriginMismatch) {
		t.Fatalf("Discover = %v, want an error that is ErrOriginMismatch", err)
	}
	if want := `sign-in metadata token_endpoint "https://evil.example/token" is not on the issuer's origin`; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q should contain %q", err, want)
	}
}

// The revocation endpoint receives the refresh token, so it must be on the
// issuer's origin too.
func TestDiscover_RejectsForeignRevocationEndpoint(t *testing.T) {
	srv := metadataServer(t, func(base string) map[string]any {
		d := goodDoc(base)
		d["revocation_endpoint"] = "https://evil.example/revoke"
		return d
	})
	_, err := Discover(t.Context(), srv.URL)
	if !errors.Is(err, ErrOriginMismatch) {
		t.Fatalf("Discover = %v, want an error that is ErrOriginMismatch", err)
	}
	if want := `sign-in metadata revocation_endpoint "https://evil.example/revoke" is not on the issuer's origin`; !strings.Contains(err.Error(), want) {
		t.Errorf("error %q should contain %q", err, want)
	}
}

// The authorization endpoint is the web app's page, on the frontend origin,
// and receives no secret: it stays exempt from the same-origin rule.
func TestDiscover_AllowsFrontendAuthorizationEndpoint(t *testing.T) {
	srv := metadataServer(t, func(base string) map[string]any {
		d := goodDoc(base)
		d["authorization_endpoint"] = "https://frontend.example.test/oauth/authorize"
		return d
	})
	md, err := Discover(t.Context(), srv.URL)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if md.AuthorizationEndpoint != "https://frontend.example.test/oauth/authorize" {
		t.Errorf("AuthorizationEndpoint = %q", md.AuthorizationEndpoint)
	}
}

func TestDiscover_DoesNotFollowRedirects(t *testing.T) {
	target := metadataServer(t, goodDoc)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
	}))
	t.Cleanup(srv.Close)
	_, err := Discover(t.Context(), srv.URL)
	if err == nil {
		t.Fatal("Discover followed a redirect")
	}
}

func TestDiscover_ServerError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	_, err := Discover(t.Context(), srv.URL)
	if err == nil || errors.Is(err, ErrNoAuthServer) {
		t.Fatalf("Discover = %v, want a plain error", err)
	}
	if !strings.Contains(err.Error(), "500") {
		t.Errorf("error %q should name the status", err)
	}
}

// An authorization server that cannot answer now (429, a 5xx, or a 200 that is
// empty, not JSON or cut off) is ErrAuthServerUnavailable, which the CLI exits
// 7 for: every refresh discovers first, so an outage must not read as a
// permanent failure. Any other status, or JSON of the wrong shape, is not.
func TestDiscover_TemporaryFailures(t *testing.T) {
	answer := func(status int, contentType, body string, declared int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", contentType)
			if declared > 0 {
				w.Header().Set("Content-Length", strconv.Itoa(declared))
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	cases := []struct {
		name      string
		handler   http.HandlerFunc
		temporary bool
		want      string
	}{
		{"429", answer(http.StatusTooManyRequests, "application/json", `{"message":"slow down"}`, 0), true, "429"},
		{"500", answer(http.StatusInternalServerError, "text/plain", "boom", 0), true, "500"},
		{"502", answer(http.StatusBadGateway, "text/html", "<html>bad gateway</html>", 0), true, "502"},
		{"503", answer(http.StatusServiceUnavailable, "application/json", `{"message":"down"}`, 0), true, "503"},
		{"captive portal page", answer(http.StatusOK, "text/html", "<html>captive portal</html>", 0), true, "invalid character"},
		{"empty 200", answer(http.StatusOK, "application/json", "", 0), true, "EOF"},
		{"cut-off 200", answer(http.StatusOK, "application/json", `{"issuer":"https://api.example.test",`, 200), true, "unexpected EOF"},

		{"400", answer(http.StatusBadRequest, "application/json", `{"message":"bad"}`, 0), false, "400"},
		{"401", answer(http.StatusUnauthorized, "application/json", `{"message":"no"}`, 0), false, "401"},
		{"403", answer(http.StatusForbidden, "text/html", "<html>blocked</html>", 0), false, "403"},
		{"JSON of the wrong shape", answer(http.StatusOK, "application/json", `["not","metadata"]`, 0), false, "cannot unmarshal"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			t.Cleanup(srv.Close)
			_, err := Discover(t.Context(), srv.URL)
			if err == nil || errors.Is(err, ErrNoAuthServer) {
				t.Fatalf("Discover = %v, want a failure that is not ErrNoAuthServer", err)
			}
			if got := errors.Is(err, ErrAuthServerUnavailable); got != tc.temporary {
				t.Errorf("errors.Is(ErrAuthServerUnavailable) = %v, want %v; err = %v", got, tc.temporary, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q should contain %q", err, tc.want)
			}
		})
	}
}

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"https://api.example.test", "https://api.example.test", true},
		{"https://api.example.test", "https://api.example.test/", true},
		{"https://api.example.test", "HTTPS://API.Example.test:443/api/v1", true},
		{"http://127.0.0.1:80", "http://127.0.0.1", true},
		{"http://127.0.0.1:8003", "http://127.0.0.1:8001", false},
		{"https://api.example.test", "http://api.example.test", false},
		{"https://api.example.test", "https://api.example.test:8443", false},
		{"https://api.example.test", "https://stage.example.test", false},
		{"https://api.example.test", "", false},
		{"", "", false},
		{"ftp://api.example.test", "ftp://api.example.test", false},
	}
	for _, tc := range cases {
		if got := SameOrigin(tc.a, tc.b); got != tc.want {
			t.Errorf("SameOrigin(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}
