package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/KilianSen/used/internal/apitoken"
	"github.com/KilianSen/used/internal/config"
)

func TestCmdToken(t *testing.T) {
	t.Setenv("USED_SYSTEM_DIR", t.TempDir())
	run := func(args ...string) error { return cmdToken(config.Config{}, args) }
	for _, args := range [][]string{
		{"create", "after", "--scope", "read,restore"},
		{"create", "--scope=workloads", "before"},
		{"list"},
		{"revoke", "before"},
	} {
		if err := run(args...); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
	}
	l, err := apitoken.List(apitoken.Path())
	if err != nil || len(l) != 1 || l[0].Name != "after" || !l[0].Has(apitoken.Restore) || l[0].Has(apitoken.Workloads) {
		t.Fatalf("%+v %v", l, err)
	}
	for _, args := range [][]string{
		{}, {"nope"}, {"create"}, {"create", "x"}, {"create", "x", "y", "--scope", "read"},
		{"create", "x", "--scope", "admin"}, {"revoke"}, {"list", "x"},
	} {
		if err := run(args...); !isUsage(err) {
			t.Errorf("%v: %v, want a usage error", args, err)
		}
	}
	if err := run("revoke", "before"); err == nil || isUsage(err) {
		t.Errorf("revoking a revoked token: %v", err)
	}
	t.Setenv("USED_SYSTEM_DIR", filepath.Join(t.TempDir(), "missing"))
	if err := run("create", "x", "--scope", "read"); err == nil || !strings.Contains(err.Error(), "install --system") {
		t.Errorf("missing dir: %v", err)
	}
}
