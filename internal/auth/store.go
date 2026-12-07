// Package auth manages per-project credential storage backed by a TOML file.
package auth

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"time"

	"github.com/BurntSushi/toml"
)

const (
	configDirName  = "qualflare"
	configFileName = "config.toml"
	fileMode       = 0o600
	dirMode        = 0o700
	schemaVersion  = 1
)

// ErrNotFound is returned by Delete when the identifier is absent. There is no
// "already exists" counterpart: the login path decides overwrites via Has(id) plus
// --force rather than a sentinel.
var ErrNotFound = errors.New("identifier not found")

// ErrLockTimeout means another qf process held the credentials lock for too
// long. It is transient: the CLI exits 7 for it.
var ErrLockTimeout = errors.New("timed out waiting for the credentials lock")

// Identifier holds the credentials saved for one project alias.
//
// A pasted token fills Token and Endpoint, the API endpoint it was saved for
// (empty for an entry saved before endpoints were recorded). An OAuth sign-in
// fills Kind, AccessToken, RefreshToken, ExpiresAt and Issuer instead. Every
// field is omitted when empty, so an entry written by Set serialises exactly as
// it did before OAuth existed.
type Identifier struct {
	Token        string    `toml:"token,omitempty"`
	Kind         string    `toml:"kind,omitempty"`
	AccessToken  string    `toml:"access_token,omitempty"`
	RefreshToken string    `toml:"refresh_token,omitempty"`
	ExpiresAt    time.Time `toml:"expires_at,omitempty"`
	Issuer       string    `toml:"issuer,omitempty"`
	Endpoint     string    `toml:"endpoint,omitempty"`
}

type fileFormat struct {
	SchemaVersion int                   `toml:"schema_version"`
	Identifiers   map[string]Identifier `toml:"identifiers"`
}

// Store is an in-memory view of the on-disk credentials file. Mutations
// only persist after Save.
type Store struct {
	path string
	data fileFormat
}

// DefaultPath returns the platform-specific path to config.toml under
// os.UserConfigDir.
func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locate user config dir: %w", err)
	}
	return filepath.Join(dir, configDirName, configFileName), nil
}

// Load reads the store at path. A missing file returns an empty store
// (not an error). A malformed file returns a wrapped error.
func Load(path string) (*Store, error) {
	s := &Store{
		path: path,
		data: fileFormat{
			SchemaVersion: schemaVersion,
			Identifiers:   map[string]Identifier{},
		},
	}
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	// Warn (don't fail — that would lock the user out) if the token file is
	// group/world-accessible, so a 0644 file doesn't silently expose the token (SEC-05).
	if info, statErr := os.Stat(path); statErr == nil && info.Mode().Perm()&0o077 != 0 {
		fmt.Fprintf(os.Stderr, "warning: %s is group/world-accessible (mode %04o); run `chmod 600 %s` to protect your API token\n", path, info.Mode().Perm(), path)
	}
	if len(b) == 0 {
		return s, nil
	}
	var parsed fileFormat
	if _, err := toml.Decode(string(b), &parsed); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if parsed.Identifiers == nil {
		parsed.Identifiers = map[string]Identifier{}
	}
	if parsed.SchemaVersion == 0 {
		parsed.SchemaVersion = schemaVersion
	}
	s.data = parsed
	return s, nil
}

// Path returns the file path the store was loaded from.
func (s *Store) Path() string { return s.path }

// KindOAuth marks an entry created by a browser sign-in.
const KindOAuth = "oauth"

// Entry returns the full stored entry for id.
func (s *Store) Entry(id string) (Identifier, bool) {
	v, ok := s.data.Identifiers[id]
	return v, ok
}

// SetOAuth inserts or replaces id with an OAuth entry. It sets Kind itself and
// drops any pasted Token, so the entry is always read as OAuth.
func (s *Store) SetOAuth(id string, c Identifier) {
	c.Kind = KindOAuth
	c.Token = ""
	s.data.Identifiers[id] = c
}

// Get returns the bearer token for id (the access token for an OAuth entry,
// the pasted token otherwise) and whether the entry exists.
func (s *Store) Get(id string) (string, bool) {
	v, ok := s.data.Identifiers[id]
	if v.Kind == KindOAuth {
		return v.AccessToken, ok
	}
	return v.Token, ok
}

// Has reports whether id is present.
func (s *Store) Has(id string) bool {
	_, ok := s.data.Identifiers[id]
	return ok
}

// Set inserts or replaces the token for id, with no endpoint recorded.
func (s *Store) Set(id, token string) {
	s.data.Identifiers[id] = Identifier{Token: token}
}

// SetBound inserts or replaces the pasted token for id, bound to the API
// endpoint it was saved for: the CLI refuses to send it anywhere else.
func (s *Store) SetBound(id, token, endpoint string) {
	s.data.Identifiers[id] = Identifier{Token: token, Endpoint: endpoint}
}

// Delete removes id. Returns ErrNotFound if absent.
func (s *Store) Delete(id string) error {
	if _, ok := s.data.Identifiers[id]; !ok {
		return ErrNotFound
	}
	delete(s.data.Identifiers, id)
	return nil
}

// List returns all identifiers sorted alphabetically.
func (s *Store) List() []string {
	out := make([]string, 0, len(s.data.Identifiers))
	for k := range s.data.Identifiers {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Save atomically writes the store to disk. Creates the parent directory
// (0700) if missing and writes the file with 0600 perms.
func (s *Store) Save() error {
	if s.path == "" {
		return errors.New("store has no path")
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}

	if s.data.SchemaVersion == 0 {
		s.data.SchemaVersion = schemaVersion
	}
	if s.data.Identifiers == nil {
		s.data.Identifiers = map[string]Identifier{}
	}

	tmp, err := os.CreateTemp(dir, ".config-*.toml")
	if err != nil {
		return fmt.Errorf("open temp file: %w", err)
	}
	tmpPath := tmp.Name()
	defer func() {
		_ = os.Remove(tmpPath)
	}()
	if err := os.Chmod(tmpPath, fileMode); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp file: %w", err)
	}

	enc := toml.NewEncoder(tmp)
	if err := enc.Encode(s.data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("encode toml: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}

	if err := renameRetrying(runtime.GOOS, os.Rename, tmpPath, s.path); err != nil {
		return fmt.Errorf("rename temp file: %w", err)
	}
	return nil
}

// renameAttemptsWindows bounds the rename retries on Windows, where another
// process holding the file open (a qf reading it, a virus scan) makes the
// rename fail for a moment. Between tries it waits 20ms, 40ms, ... (200ms in
// all).
const renameAttemptsWindows = 5

// renameRetrying renames from to to, retrying briefly on Windows.
func renameRetrying(goos string, rename func(string, string) error, from, to string) error {
	attempts := 1
	if goos == "windows" {
		attempts = renameAttemptsWindows
	}
	var err error
	for i := range attempts {
		if i > 0 {
			time.Sleep(time.Duration(i) * 20 * time.Millisecond)
		}
		if err = rename(from, to); err == nil {
			return nil
		}
	}
	return err
}
