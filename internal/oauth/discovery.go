// Package oauth signs the CLI in through Qualflare's OAuth 2.1 authorization
// server: metadata discovery (RFC 8414), the authorization code flow with PKCE
// S256, and a loopback redirect (RFC 8252) or a copy-the-code fallback.
package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrNoAuthServer means the API has no authorization server: the metadata
// document is absent or does not describe the authorization code flow. The
// caller falls back to a pasted token.
var ErrNoAuthServer = errors.New("no OAuth authorization server")

// ErrOriginMismatch means a sign-in or its tokens belong to another server than
// the one in use: the metadata names another issuer or puts its token or
// revocation endpoint on another origin, or a saved sign-in is used against
// another API endpoint. The CLI exits 3 for it.
var ErrOriginMismatch = errors.New("origin mismatch")

// ErrAuthServerUnavailable means the authorization server could not answer the
// metadata request now: it sent 429 or a 5xx, or a 200 that is empty, not JSON
// (a captive portal's page) or cut off. Every refresh and sign-in discovers
// first, so the CLI exits 7 for it (retry later), as for the same answer from
// the API.
var ErrAuthServerUnavailable = errors.New("sign-in server temporarily unavailable")

const (
	wellKnownPath   = "/.well-known/oauth-authorization-server"
	discoverTimeout = 15 * time.Second
	maxMetadataSize = 1 << 20
)

// Metadata is the part of the authorization server metadata the CLI uses.
type Metadata struct {
	Issuer                string
	AuthorizationEndpoint string
	TokenEndpoint         string
	RevocationEndpoint    string
}

type metadataDoc struct {
	Issuer                string `json:"issuer"`
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	RevocationEndpoint    string `json:"revocation_endpoint"`
}

// noRedirectClient refuses redirects, so a metadata or token request is never
// steered to another host.
func noRedirectClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// Discover fetches the authorization server metadata for apiEndpoint. The
// issuer must be apiEndpoint's origin, and the token and revocation endpoints
// must be on it, so tokens are never requested from or sent to a host other
// than the API the user configured.
func Discover(ctx context.Context, apiEndpoint string) (Metadata, error) {
	origin, err := originOf(apiEndpoint)
	if err != nil {
		return Metadata{}, fmt.Errorf("API endpoint %q: %w", apiEndpoint, err)
	}
	ctx, cancel := context.WithTimeout(ctx, discoverTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+wellKnownPath, nil)
	if err != nil {
		return Metadata{}, fmt.Errorf("build metadata request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := noRedirectClient(discoverTimeout).Do(req)
	if err != nil {
		return Metadata{}, fmt.Errorf("fetch sign-in metadata: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode == http.StatusNotFound:
		return Metadata{}, ErrNoAuthServer
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500:
		return Metadata{}, fmt.Errorf("fetch sign-in metadata: %w: status %d from %s",
			ErrAuthServerUnavailable, resp.StatusCode, origin+wellKnownPath)
	case resp.StatusCode != http.StatusOK:
		return Metadata{}, fmt.Errorf("fetch sign-in metadata: unexpected status %d from %s", resp.StatusCode, origin+wellKnownPath)
	}

	var doc metadataDoc
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMetadataSize)).Decode(&doc); err != nil {
		if notJSON(err) {
			return Metadata{}, fmt.Errorf("parse sign-in metadata: %w: %w", ErrAuthServerUnavailable, err)
		}
		return Metadata{}, fmt.Errorf("parse sign-in metadata: %w", err)
	}
	if doc.AuthorizationEndpoint == "" || doc.TokenEndpoint == "" {
		return Metadata{}, ErrNoAuthServer
	}
	if doc.Issuer != origin {
		return Metadata{}, fmt.Errorf("%w: sign-in metadata names issuer %q, want %q", ErrOriginMismatch, doc.Issuer, origin)
	}
	// The authorization endpoint is the web app's page, on its own origin, and
	// receives nothing secret. The token and revocation endpoints receive the
	// code, the PKCE verifier and the refresh token, so they must be on the
	// issuer's origin.
	endpoints := []struct {
		name, raw    string
		issuerOrigin bool
	}{
		{"authorization_endpoint", doc.AuthorizationEndpoint, false},
		{"token_endpoint", doc.TokenEndpoint, true},
		{"revocation_endpoint", doc.RevocationEndpoint, true},
	}
	for _, e := range endpoints {
		if e.raw == "" {
			continue // only revocation_endpoint is optional; the others are checked above
		}
		if err := checkEndpoint(e.raw); err != nil {
			return Metadata{}, fmt.Errorf("sign-in metadata %s %q: %w", e.name, e.raw, err)
		}
		if e.issuerOrigin && !SameOrigin(doc.Issuer, e.raw) {
			return Metadata{}, fmt.Errorf("%w: sign-in metadata %s %q is not on the issuer's origin", ErrOriginMismatch, e.name, e.raw)
		}
	}
	return Metadata(doc), nil
}

// notJSON reports whether a metadata decode failed because the 200 answer was
// empty, not JSON (a captive portal's page) or cut off on the way: an answer
// that is not the server's. JSON of the wrong shape is the server's own
// answer, and a read error such as a cancellation keeps its own meaning.
func notJSON(err error) bool {
	var syntaxErr *json.SyntaxError
	return errors.As(err, &syntaxErr) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// originOf returns scheme://host[:port] of an absolute http(s) URL, with the
// host lower-cased as servers print it.
func originOf(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	if (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", errors.New("want an absolute http(s) URL")
	}
	return u.Scheme + "://" + strings.ToLower(u.Host), nil
}

// SameOrigin reports whether a and b are absolute http(s) URLs on the same
// origin: scheme, host (any case) and port, a scheme's default port written or
// not. Paths and trailing slashes are ignored.
func SameOrigin(a, b string) bool {
	oa, okA := canonicalOrigin(a)
	ob, okB := canonicalOrigin(b)
	return okA && okB && oa == ob
}

func canonicalOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return "", false
	}
	port := u.Port()
	if port == "" {
		port = map[string]string{"https": "443", "http": "80"}[u.Scheme]
	}
	return u.Scheme + "://" + strings.ToLower(u.Hostname()) + ":" + port, true
}

// checkEndpoint accepts an absolute https URL, or http on a loopback host (a
// local server, as QF_API_URL allows).
func checkEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	switch {
	case u.Host == "":
		return errors.New("not an absolute URL")
	case u.Scheme == "https":
		return nil
	case u.Scheme == "http" && isLoopbackHost(u.Hostname()):
		return nil
	default:
		return errors.New("must be https")
	}
}

func isLoopbackHost(host string) bool {
	switch strings.ToLower(host) {
	case "127.0.0.1", "::1", "localhost":
		return true
	}
	return false
}
