package main

import (
	"errors"
	"testing"

	"github.com/KilianSen/used/internal/config"
)

// isUsage: the command exits 2, as DESIGN.md §6.7 has it for usage errors.
func isUsage(err error) bool {
	exit, ok := errors.AsType[exitCode](err)
	return ok && exit == 2
}

func TestUsageErrorsExit2(t *testing.T) {
	cfg := config.Config{Socket: t.TempDir() + "/none.sock"}
	t.Setenv("USED_API", "")
	for _, c := range []struct {
		name string
		run  func(config.Config, []string) error
		args []string
	}{
		{"restore without --at", cmdRestore, nil},
		{"restore with an extra argument", cmdRestore, []string{"status", "now"}},
		{"restore with a bad time", cmdRestore, []string{"--at", "yesterday"}},
		{"exec without a command", cmdExec, []string{"--tag", "x"}},
	} {
		if err := c.run(cfg, c.args); !isUsage(err) {
			t.Errorf("%s: %v, want a usage error", c.name, err)
		}
	}
}
