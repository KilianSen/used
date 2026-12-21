// Package apitoken keeps the named tokens for the system daemon's TCP
// listener. TCP says nothing about the caller, so a token is all a client has:
// each has a name (to revoke it by) and only the scopes it was given. The file
// holds hashes, so reading it doesn't let anyone in.
package apitoken

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/KilianSen/used/internal/config"
	"github.com/KilianSen/used/internal/sysdir"
)

// Scope is one kind of request a token allows.
type Scope string

const (
	Read      Scope = "read"
	Workloads Scope = "workloads"
	Restore   Scope = "restore"
)

var known = []Scope{Read, Workloads, Restore}

// Token describes a token; only its holder knows the secret.
type Token struct {
	Name    string    `json:"name"`
	Scopes  []Scope   `json:"scopes"`
	Created time.Time `json:"created"`
}

// Has reports whether the token has scope s; no scope implies another.
func (t Token) Has(s Scope) bool { return slices.Contains(t.Scopes, s) }

// record is a token as stored.
type record struct {
	Token
	SHA256 string `json:"sha256"`
}

type file struct {
	Tokens []record `json:"tokens"`
}

const prefix = "used_" // makes a leaked token recognizable (secret scanners)

var secretLen = len(newSecret())

func newSecret() string { return prefix + strings.ToLower(rand.Text()+rand.Text()) }

var nameRE = regexp.MustCompile(`^[a-z0-9._-]{1,64}$`)

// ParseScopes parses a comma separated list.
func ParseScopes(s string) ([]Scope, error) {
	var out []Scope
	for part := range strings.SplitSeq(s, ",") {
		out = append(out, Scope(strings.TrimSpace(part)))
	}
	return checkScopes(out)
}

// checkScopes returns scopes without duplicates.
func checkScopes(scopes []Scope) ([]Scope, error) {
	var out []Scope
	for _, sc := range scopes {
		if !slices.Contains(known, sc) {
			return nil, fmt.Errorf("unknown scope %q (want read, workloads or restore)", sc)
		}
		if !slices.Contains(out, sc) {
			out = append(out, sc)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("a token needs at least one scope: read, workloads, restore")
	}
	return out, nil
}

// Path is where the system daemon looks for tokens.
func Path() string { return filepath.Join(config.SystemDir(), "tokens.json") }

// Create adds a token and returns its secret, which can't be shown again.
func Create(path, name string, scopes []Scope, now time.Time) (secret string, err error) {
	if !nameRE.MatchString(name) {
		return "", fmt.Errorf("bad token name %q: use 1 to 64 of a-z 0-9 . _ -", name)
	}
	if scopes, err = checkScopes(scopes); err != nil {
		return "", err
	}
	secret = newSecret()
	sum := sha256.Sum256([]byte(secret))
	err = update(path, func(recs []record) ([]record, error) {
		if indexOf(recs, name) >= 0 {
			return nil, fmt.Errorf("a token named %q already exists; revoke it first or pick another name", name)
		}
		return append(recs, record{
			Token:  Token{Name: name, Scopes: scopes, Created: now.UTC().Truncate(time.Second)},
			SHA256: hex.EncodeToString(sum[:]),
		}), nil
	})
	if err != nil {
		return "", err
	}
	return secret, nil
}

// List returns all tokens in the order they were created.
func List(path string) ([]Token, error) {
	recs, err := load(path)
	if err != nil {
		return nil, err
	}
	out := make([]Token, 0, len(recs))
	for _, r := range recs {
		out = append(out, r.Token)
	}
	return out, nil
}

// Revoke removes a token; a running daemon refuses it from the next request on.
func Revoke(path, name string) error {
	return update(path, func(recs []record) ([]record, error) {
		i := indexOf(recs, name)
		if i < 0 {
			return nil, fmt.Errorf("no token named %q", name)
		}
		return slices.Delete(recs, i, i+1), nil
	})
}

func indexOf(recs []record, name string) int {
	return slices.IndexFunc(recs, func(r record) bool { return r.Name == name })
}

// load reads the file; a missing one holds no tokens.
func load(path string) ([]record, error) {
	b, err := os.ReadFile(path)
	// On Windows opening fails for a moment while the file is being replaced.
	for i := 0; i < 50 && err != nil && !errors.Is(err, fs.ErrNotExist) && runtime.GOOS == "windows"; i++ {
		time.Sleep(5 * time.Millisecond)
		b, err = os.ReadFile(path)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("%s is damaged: %w", path, err)
	}
	for _, r := range f.Tokens {
		if h, err := hex.DecodeString(r.SHA256); err != nil || len(h) != sha256.Size || r.Name == "" {
			return nil, fmt.Errorf("%s is damaged: bad entry %q", path, r.Name)
		}
	}
	return f.Tokens, nil
}

// update changes the file under a lock: two commands at once must not undo a
// revocation by writing back an older copy.
func update(path string, change func([]record) ([]record, error)) error {
	unlock, err := lock(path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	recs, err := load(path)
	if err != nil {
		return err
	}
	if recs, err = change(recs); err != nil {
		return err
	}
	b, err := json.MarshalIndent(file{Tokens: recs}, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	// Windows can't replace a file while the daemon is reading it: try again.
	for range 100 {
		if err = sysdir.WritePrivate(path, b); err == nil {
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
	return err
}

func lock(path string) (unlock func(), err error) {
	denied := 0 // in a row
	for range 100 {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			f.Close()
			return func() { os.Remove(path) }, nil
		}
		// Windows also says "access denied" while the old lock is being deleted.
		if errors.Is(err, fs.ErrExist) {
			denied = 0
		} else if denied++; runtime.GOOS != "windows" || !errors.Is(err, fs.ErrPermission) || denied > 10 {
			return nil, err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return nil, fmt.Errorf("another `used token` command is changing the tokens; if none is running, delete %s", path)
}

// Store answers which token a secret belongs to, for the daemon.
type Store struct {
	path string
	mu   sync.Mutex // one reader at a time leaves gaps in which the file can be replaced
}

func NewStore(path string) *Store { return &Store{path: path} }

// Lookup finds the token for secret. It reads the file every time: it is
// small, and a cache checked by mtime could miss a revocation. Anything that
// doesn't look like a secret is refused before touching the disk.
func (s *Store) Lookup(secret string) (Token, bool) {
	if len(secret) != secretLen || !strings.HasPrefix(secret, prefix) {
		return Token{}, false
	}
	s.mu.Lock()
	recs, err := load(s.path)
	s.mu.Unlock()
	if err != nil {
		return Token{}, false
	}
	sum := sha256.Sum256([]byte(secret))
	got := []byte(hex.EncodeToString(sum[:]))
	var found Token
	ok := false
	for _, r := range recs {
		if subtle.ConstantTimeCompare(got, []byte(strings.ToLower(r.SHA256))) == 1 {
			found, ok = r.Token, true
		}
	}
	return found, ok
}
