package power

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"strconv"
	"strings"
	"syscall"
)

func can(a Action) error {
	if a == ActHibernate {
		return errors.New("macOS has no way to ask for hibernation; use sleep")
	}
	return nil
}

func do(a Action, force bool, reason string) error {
	if a == ActSleep {
		if !force {
			out, err := run("/usr/bin/pmset", "-g", "assertions")
			if err != nil {
				return fmt.Errorf("can't tell whether something blocks sleep: %w", err)
			}
			if who := sleepAssertions(string(out)); len(who) > 0 {
				return blocked("sleep is blocked by %s", strings.Join(who, ", "))
			}
		}
		_, err := run("/usr/bin/pmset", "sleepnow")
		return err
	}

	if os.Geteuid() != 0 {
		return errors.New("shutting down needs root")
	}
	if !force {
		// shutdown(8) kills apps without asking them to save.
		name, err := consoleUser()
		if err != nil {
			return fmt.Errorf("can't tell whether somebody is logged in: %w", err)
		}
		if name != "" {
			return fmt.Errorf("%s is logged in, and shutting down would kill their apps", name)
		}
	}
	args := []string{"-h", "now"}
	if reason != "" {
		args = append(args, reason)
	}
	// Not run: shutdown leaves a child behind that does the work and would
	// die writing to our closed pipe.
	ctx, cancel := context.WithTimeout(context.Background(), runTimeout)
	defer cancel()
	if err := exec.CommandContext(ctx, "/sbin/shutdown", args...).Run(); err != nil {
		return fmt.Errorf("/sbin/shutdown: %w", err)
	}
	return nil
}

// consoleUser is who is logged in at the screen: they own the console, and
// root does at the login window ("").
func consoleUser() (string, error) {
	st, err := os.Stat("/dev/console")
	if err != nil {
		return "", err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.New("no owner for /dev/console")
	}
	if sys.Uid == 0 {
		return "", nil
	}
	uid := strconv.Itoa(int(sys.Uid))
	if u, err := user.LookupId(uid); err == nil {
		return u.Username, nil
	}
	return "user " + uid, nil
}
