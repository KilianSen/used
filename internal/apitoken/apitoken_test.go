package apitoken

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseScopes(t *testing.T) {
	got, err := ParseScopes("read, restore,read")
	if err != nil || len(got) != 2 || got[0] != Read || got[1] != Restore {
		t.Fatalf("%v %v", got, err)
	}
	for _, bad := range []string{"", " ", ",", "read,", "admin", "read,admin", "READ"} {
		if got, err := ParseScopes(bad); err == nil {
			t.Errorf("%q gave %v", bad, got)
		}
	}
}

func create(t *testing.T, path, name string, scopes ...Scope) string {
	t.Helper()
	secret, err := Create(path, name, scopes, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

func TestLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	s := NewStore(path)
	if l, err := List(path); err != nil || len(l) != 0 {
		t.Fatalf("missing file: %v %v", l, err)
	}
	a := create(t, path, "a", Read)
	b := create(t, path, "b", Read, Workloads)
	if !strings.HasPrefix(a, "used_") || a == b {
		t.Fatalf("secrets %q %q", a, b)
	}
	if raw, _ := os.ReadFile(path); strings.Contains(string(raw), a[5:]) {
		t.Fatal("the secret is in the file")
	}
	tok, ok := s.Lookup(b)
	if !ok || tok.Name != "b" || !tok.Has(Workloads) || tok.Has(Restore) {
		t.Fatalf("%+v %t", tok, ok)
	}
	for _, bad := range []string{"", "used_", a[:len(a)-1], a + "x", strings.ToUpper(a), "used_" + strings.Repeat("a", len(a)-5)} {
		if _, ok := s.Lookup(bad); ok {
			t.Errorf("%q got in", bad)
		}
	}
	if _, err := Create(path, "a", []Scope{Read}, time.Now()); err == nil {
		t.Error("duplicate name accepted")
	}
	if err := Revoke(path, "a"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Lookup(a); ok { // at once
		t.Error("revoked token still works")
	}
	create(t, path, "a", Read)
	if _, ok := s.Lookup(a); ok {
		t.Error("the old secret works for the new token of the same name")
	}
	if err := Revoke(path, "nope"); err == nil {
		t.Error("unknown name revoked")
	}
	if l, err := List(path); err != nil || len(l) != 2 || l[0].Name != "b" || l[0].Created.IsZero() {
		t.Fatalf("%+v %v", l, err)
	}
}

// Same size, same mtime: only the content tells that the token is gone.
func TestRevocationWithSameMtime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	at := time.Now().Truncate(time.Second)
	s := NewStore(path)
	secret, err := Create(path, "a", []Scope{Read}, at)
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(path, at, at)
	if _, ok := s.Lookup(secret); !ok {
		t.Fatal("valid token refused")
	}
	if err := Revoke(path, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := Create(path, "a", []Scope{Read}, at); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(path, at, at)
	if _, ok := s.Lookup(secret); ok {
		t.Error("revoked token still works")
	}
}

func TestCreateRejects(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	for _, name := range []string{"", "Upper", "a b", "a\n", "ä", strings.Repeat("a", 65)} {
		if _, err := Create(path, name, []Scope{Read}, time.Now()); err == nil {
			t.Errorf("name %q accepted", name)
		}
	}
	for _, sc := range [][]Scope{nil, {"admin"}} {
		if _, err := Create(path, "a", sc, time.Now()); err == nil {
			t.Errorf("scopes %v accepted", sc)
		}
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("a refused token wrote the file")
	}
}

func TestDamagedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	secret := create(t, path, "a", Read)
	good, _ := os.ReadFile(path)
	s := NewStore(path)
	for _, bad := range []string{"", "{", string(good[:len(good)-4]), string(good) + "x",
		strings.Replace(string(good), "]\n}", `,{"name":"b","scopes":["read"],"sha256":""}]}`, 1)} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, ok := s.Lookup(secret); ok {
			t.Errorf("got in with file %q", bad)
		}
		if _, err := List(path); err == nil {
			t.Errorf("List accepted %q", bad)
		}
		if _, err := Create(path, "b", []Scope{Read}, time.Now()); err == nil {
			t.Errorf("Create replaced the damaged file %q", bad)
		}
	}
	_ = os.WriteFile(path, good, 0o600)
	if _, ok := s.Lookup(secret); !ok {
		t.Error("repaired file not picked up")
	}
	_ = os.Remove(path)
	if _, ok := s.Lookup(secret); ok {
		t.Error("got in without a file")
	}
}

// Lookups keep working while tokens change, and parallel changes lose nothing.
func TestConcurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tokens.json")
	s := NewStore(path)
	keep := create(t, path, "keep", Read)
	stop := make(chan struct{})
	var readers, writers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, ok := s.Lookup(keep); !ok {
					t.Error("a valid token was refused during a change")
					return
				}
			}
		})
	}
	for i := range 4 {
		writers.Go(func() {
			name := fmt.Sprintf("t%d", i)
			for range 5 {
				secret, err := Create(path, name, []Scope{Read}, time.Now())
				if err != nil {
					t.Error(err)
					return
				}
				if err := Revoke(path, name); err != nil {
					t.Error(err)
					return
				}
				if _, ok := s.Lookup(secret); ok {
					t.Error("revoked token still works")
				}
			}
		})
	}
	writers.Wait()
	close(stop)
	readers.Wait()
	if l, err := List(path); err != nil || len(l) != 1 {
		t.Errorf("%v %v", l, err)
	}
	if _, err := os.Stat(path + ".lock"); err == nil {
		t.Error("lock file left")
	}
}
