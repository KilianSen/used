package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/KilianSen/used/internal/config"
	"github.com/KilianSen/used/internal/record"
)

func TestCmdLearn(t *testing.T) {
	t.Setenv("USED_SYSTEM_DIR", t.TempDir())
	cfg, _ := config.Default("")
	for _, args := range [][]string{nil, {"nope"}} {
		if err := cmdLearn(cfg, args); !errors.Is(err, exitCode(2)) {
			t.Errorf("%v: %v, want a usage error", args, err)
		}
	}
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("permissions don't keep this user out")
	}
	dir := filepath.Join(t.TempDir(), "record")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	day := func(name string, mode os.FileMode) {
		at, _ := time.Parse(time.DateOnly, name)
		b, _ := json.Marshal(record.Line{At: at, State: "active", Why: record.Minute})
		if err := os.WriteFile(filepath.Join(dir, name+".jsonl"), append(b, '\n'), mode); err != nil {
			t.Fatal(err)
		}
	}
	day("2026-01-05", 0o600)
	day("2026-01-06", 0o000)
	// One file it can't read: the rest still counts.
	if err := cmdLearn(cfg, []string{"eval", "--dir", dir, "--json"}); err != nil {
		t.Errorf("one unreadable file: %v", err)
	}
	// None readable, and not the system's: no advice to use sudo.
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700) //nolint:errcheck // for the cleanup
	if err := cmdLearn(cfg, []string{"eval", "--dir", dir}); err == nil || strings.Contains(err.Error(), "sudo") {
		t.Errorf("unreadable: %v", err)
	}
}
