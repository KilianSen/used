package sysdir

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestWriteAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "token")
	if err := WritePrivate(p, []byte("one")); err != nil {
		t.Fatal(err)
	}
	if err := WritePrivate(p, []byte("two")); err != nil { // replaces
		t.Fatal(err)
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "two" {
		t.Fatalf("%q %v", b, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Fatalf("temp files left: %v", entries)
	}
	if err := MakePrivate(filepath.Join(dir, "missing")); err != nil {
		t.Fatal(err)
	}
}

// A directory an ordinary user created (the test's temp dir) must fail the
// check when we aren't in test mode.
func TestCheckRejectsUserOwnedDir(t *testing.T) {
	if os.Getenv("USED_SYSTEM_DIR") != "" {
		t.Skip("test mode")
	}
	dir := t.TempDir()
	err := Check(dir)
	if isRoot() {
		t.Skip("an admin owns the temp dir")
	}
	if _, ok := errors.AsType[*Insecure](err); !ok {
		t.Fatalf("want Insecure, got %v", err)
	}
	t.Log(err)
}
