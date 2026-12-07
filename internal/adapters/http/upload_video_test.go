package http

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestUploadVideoRoundTrip exercises the full presigned-URL flow against two
// httptest servers: one standing in for the Qualflare API (the presign POST)
// and one standing in for R2 (the PUT target the presign response points at).
// Built in dependency order — the PUT-target server first, so its URL is
// known before the presign server's handler is written.
func TestUploadVideoRoundTrip(t *testing.T) {
	var gotPutBody []byte
	var gotPutContentType string
	var gotPutToken string

	putServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading PUT body: %v", err)
		}
		gotPutBody = body
		gotPutContentType = r.Header.Get("Content-Type")
		gotPutToken = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer putServer.Close()

	var gotPresignBody []byte
	presignServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var err error
		gotPresignBody, err = io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("reading presign body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"uploadUrl":"` + putServer.URL + `","storageKey":"case-run-attachments/proj/1.mp4"}`))
	}))
	defer presignServer.Close()

	client := NewHTTPClient(&stubConfig{endpoint: presignServer.URL, apiKey: "test-token"})
	defer client.Close()

	dir := t.TempDir()
	videoPath := filepath.Join(dir, "clip.mp4")
	if err := os.WriteFile(videoPath, []byte("fake-video-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}

	storageKey, fileSize, err := client.UploadVideo(context.Background(), videoPath, "video/mp4")
	if err != nil {
		t.Fatalf("UploadVideo error: %v", err)
	}
	if storageKey != "case-run-attachments/proj/1.mp4" {
		t.Errorf("storageKey = %q", storageKey)
	}
	if fileSize != int64(len("fake-video-bytes")) {
		t.Errorf("fileSize = %d, want %d", fileSize, len("fake-video-bytes"))
	}
	if string(gotPutBody) != "fake-video-bytes" {
		t.Errorf("PUT body = %q", gotPutBody)
	}
	if gotPutContentType != "video/mp4" {
		t.Errorf("PUT Content-Type = %q", gotPutContentType)
	}
	// The presigned URL is itself the credential; forwarding the token to R2
	// would leak the Qualflare API token to a third-party host.
	if gotPutToken != "" {
		t.Errorf("Authorization was sent on the PUT = %q, want no auth header", gotPutToken)
	}
	presignBody := string(gotPresignBody)
	if !strings.Contains(presignBody, `"filename":"clip.mp4"`) ||
		!strings.Contains(presignBody, `"mimeType":"video/mp4"`) ||
		!strings.Contains(presignBody, `"fileSize":16`) {
		t.Errorf("presign request body = %q, missing expected fields", presignBody)
	}
}

// TestUploadVideoRespectsShorterParentDeadline guards UploadVideo's internal
// 5-minute upload budget: it must be DERIVED from the caller's ctx
// (context.WithTimeout(ctx, 5*time.Minute), composing with whatever deadline
// ctx already carries) rather than replacing it with a detached timeout built
// from context.Background(). A parent context that is already past its
// deadline is passed in; both httptest servers would otherwise answer
// instantly, so the only thing that can make the call fail is the expired
// parent deadline still being honored. If UploadVideo instead built its
// 5-minute timeout from a fresh context.Background(), the expired parent
// deadline would be silently dropped and this call would succeed.
func TestUploadVideoRespectsShorterParentDeadline(t *testing.T) {
	putServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer putServer.Close()

	presignServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"uploadUrl":"` + putServer.URL + `","storageKey":"x"}`))
	}))
	defer presignServer.Close()

	client := NewHTTPClient(&stubConfig{endpoint: presignServer.URL, apiKey: "test-token"})
	defer client.Close()

	dir := t.TempDir()
	videoPath := filepath.Join(dir, "clip.mp4")
	if err := os.WriteFile(videoPath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	start := time.Now()
	_, _, err := client.UploadVideo(ctx, videoPath, "video/mp4")
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("UploadVideo() = nil error, want the already-expired parent deadline to fail the call")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("UploadVideo() error = %v, want it to wrap context.DeadlineExceeded", err)
	}
	// Generous bound: the point is "failed immediately", not "waited anywhere
	// close to the internal 5-minute timeout".
	if elapsed > 5*time.Second {
		t.Errorf("UploadVideo() took %v, want it to fail immediately on the expired parent deadline", elapsed)
	}
}

// presignStub answers the presign POST with uploadURL as the PUT target.
func presignStub(t *testing.T, uploadURL string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"uploadUrl":"` + uploadURL + `","storageKey":"case-run-attachments/proj/1.png"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func uploadAttachment(t *testing.T, ctx context.Context, presignURL string) (string, error) {
	t.Helper()
	client := NewHTTPClient(&stubConfig{endpoint: presignURL, apiKey: "test-token"})
	t.Cleanup(client.Close)
	key, _, err := client.UploadAttachment(ctx, []byte("png-bytes"), "image/png", "shot.png")
	return key, err
}

// A presigned URL on plain http to a non-loopback host is refused before any
// connection is tried: the bytes and the signature would travel in the clear.
func TestUpload_RejectsPlainHTTPHost(t *testing.T) {
	presign := presignStub(t, "http://files.example/put?sig=SECRET")

	_, err := uploadAttachment(t, context.Background(), presign.URL)
	if err == nil {
		t.Fatal("UploadAttachment() = nil error, want the plain-http upload URL refused")
	}
	msg := err.Error()
	if !strings.Contains(msg, "must be https") {
		t.Errorf("error = %q, want it to say the upload URL must be https", msg)
	}
	for _, leak := range []string{"SECRET", "sig="} {
		if strings.Contains(msg, leak) {
			t.Errorf("error = %q, contains %q from the signed query", msg, leak)
		}
	}
	// A dial or DNS failure in the text would mean a connection was tried.
	for _, tried := range []string{"dial", "no such host"} {
		if strings.Contains(msg, tried) {
			t.Errorf("error = %q, contains %q: a connection was attempted", msg, tried)
		}
	}
}

// Plain http stays allowed for a loopback host (the httptest servers, a local
// stack).
func TestUpload_LoopbackHTTPAllowed(t *testing.T) {
	var gotBody []byte
	putServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(putServer.Close)
	presign := presignStub(t, putServer.URL+"/put?sig=abc")

	key, err := uploadAttachment(t, context.Background(), presign.URL)
	if err != nil {
		t.Fatalf("UploadAttachment() error = %v, want the loopback PUT to succeed", err)
	}
	if string(gotBody) != "png-bytes" {
		t.Errorf("PUT body = %q, want %q", gotBody, "png-bytes")
	}
	if key != "case-run-attachments/proj/1.png" {
		t.Errorf("storage key = %q, want %q", key, "case-run-attachments/proj/1.png")
	}
}

// The PUT never follows a redirect: the signed request (and its bytes) must
// not be replayed to a host the presign answer did not name.
func TestUpload_PutDoesNotFollowRedirect(t *testing.T) {
	var secondHits atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(second.Close)
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, second.URL+"/elsewhere", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(first.Close)
	presign := presignStub(t, first.URL+"/put?sig=abc")

	_, err := uploadAttachment(t, context.Background(), presign.URL)
	if err == nil {
		t.Fatal("UploadAttachment() = nil error, want the 307 to fail the PUT")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Op != "upload-put" {
		t.Fatalf("error = %#v, want an upload-put APIError", err)
	}
	if !strings.Contains(err.Error(), "PUT failed with status 307") {
		t.Errorf("error = %q, want it to name status 307", err)
	}
	if n := secondHits.Load(); n != 0 {
		t.Errorf("redirect target received %d request(s), want 0", n)
	}
}

// A PUT transport failure must not echo the signed URL: *url.Error's text
// carries the full URL, query included.
func TestUpload_PutErrorHidesSignedURL(t *testing.T) {
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closed.URL
	closed.Close()
	presign := presignStub(t, closedURL+"/put?X-Signature=SECRET")

	_, err := uploadAttachment(t, context.Background(), presign.URL)
	if err == nil {
		t.Fatal("UploadAttachment() = nil error, want the closed port to fail the PUT")
	}
	for _, leak := range []string{"SECRET", "X-Signature"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("error = %q, contains %q from the signed URL", err, leak)
		}
	}
	var netErr net.Error
	if !errors.As(err, &netErr) {
		t.Errorf("error = %#v, want it to still satisfy net.Error (exit 7)", err)
	}
}

// CLI-005: a PUT that runs past the deadline stays a timeout net.Error (exit 7)
// once the *url.Error around it is dropped, and its text hides the signed URL.
func TestUpload_PutTimeoutMapsToTransient(t *testing.T) {
	putServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // lets the server notice the client hang up
		select {
		case <-time.After(500 * time.Millisecond):
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(putServer.Close)
	presign := presignStub(t, putServer.URL+"/put?X-Signature=SECRET")

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := uploadAttachment(t, ctx, presign.URL)
	if err == nil {
		t.Fatal("UploadAttachment() = nil error, want the slow PUT to time out")
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		t.Errorf("error = %#v, still wraps *url.Error (whose text carries the URL)", err)
	}
	var netErr net.Error
	if !errors.As(err, &netErr) || !netErr.Timeout() {
		t.Errorf("error = %#v, want a net.Error with Timeout() true", err)
	}
	for _, leak := range []string{"SECRET", "X-Signature"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("error = %q, contains %q from the signed URL", err, leak)
		}
	}
}
