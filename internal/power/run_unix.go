//go:build !windows

package power

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

const runTimeout = 20 * time.Second

// run runs a tool given by absolute path (we are root: no $PATH lookup) and
// returns its output, with what it complained about in the error.
func run(path string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, args...).Output()
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("%s: no answer after %v", path, runTimeout)
	}
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		if msg := strings.TrimSpace(string(ee.Stderr)); msg != "" {
			return nil, fmt.Errorf("%s: %s", path, msg)
		}
	}
	return nil, fmt.Errorf("%s: %w", path, err)
}
