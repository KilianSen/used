package power

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

// tool finds a systemd tool in the system directories only.
func tool(name string) (string, error) {
	for _, dir := range []string{"/usr/bin/", "/bin/", "/run/current-system/sw/bin/"} { // the last is NixOS
		if st, err := os.Stat(dir + name); err == nil && st.Mode().IsRegular() && st.Mode()&0o111 != 0 {
			return dir + name, nil
		}
	}
	return "", fmt.Errorf("%s not found: this needs systemd", name)
}

// logind calls a method without arguments and returns the reply as JSON.
func logind(method string) ([]byte, error) {
	busctl, err := tool("busctl")
	if err != nil {
		return nil, err
	}
	return run(busctl, "--system", "--json=short", "call", "org.freedesktop.login1",
		"/org/freedesktop/login1", "org.freedesktop.login1.Manager", method)
}

func can(a Action) error {
	if _, err := tool("systemctl"); err != nil {
		return err
	}
	// What sd_booted(3) checks; false in most containers.
	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return errors.New("systemd isn't running this machine")
	}
	method := map[Action]string{ActShutdown: "CanPowerOff", ActSleep: "CanSuspend", ActHibernate: "CanHibernate"}[a]
	if out, err := logind(method); err == nil {
		if answer, err := parseCan(out); err == nil {
			return canAnswer(a, answer)
		}
	}
	// No logind: systemctl then starts the target itself.
	if a == ActShutdown {
		return nil
	}
	state, err := os.ReadFile("/sys/power/state")
	if err != nil {
		return fmt.Errorf("can't tell whether this machine can %s: %w", a, err)
	}
	return canState(a, string(state))
}

func parseCan(out []byte) (string, error) {
	var r struct{ Data []string }
	if err := json.Unmarshal(out, &r); err != nil {
		return "", err
	}
	if len(r.Data) != 1 {
		return "", errors.New("unexpected answer from logind")
	}
	return r.Data[0], nil
}

// canAnswer: anything but these two ("yes", "challenge", an inhibitor in the
// way) means that the machine is able to.
func canAnswer(a Action, answer string) error {
	switch answer {
	case "na":
		return fmt.Errorf("this machine doesn't support %s (says logind)", a)
	case "no":
		return fmt.Errorf("logind doesn't allow %s", a)
	}
	return nil
}

// canState reads /sys/power/state.
func canState(a Action, state string) error {
	have := strings.Fields(state)
	if a == ActHibernate && slices.Contains(have, "disk") {
		return nil
	}
	if a == ActSleep && slices.ContainsFunc(have, func(s string) bool { return s != "disk" }) {
		return nil
	}
	return fmt.Errorf("the kernel doesn't support %s (/sys/power/state: %q)", a, strings.TrimSpace(state))
}

func do(a Action, force bool, reason string) error {
	systemctl, err := tool("systemctl")
	if err != nil {
		return err
	}
	if !force {
		// Not --check-inhibitors=yes: that also refuses because somebody is
		// logged in, and an idle desktop is.
		out, err := logind("ListInhibitors")
		if err != nil {
			return fmt.Errorf("can't tell whether something blocks %s: %w", a, err)
		}
		who, err := blockers(out, a)
		if err != nil {
			return fmt.Errorf("can't tell whether something blocks %s: %w", a, err)
		}
		if len(who) > 0 {
			return blocked("%s is blocked by %s", a, strings.Join(who, ", "))
		}
	}
	_, err = run(systemctl, systemctlArgs(a, force, reason)...)
	return err
}

func systemctlArgs(a Action, force bool, reason string) []string {
	verb := map[Action]string{ActShutdown: "poweroff", ActSleep: "suspend", ActHibernate: "hibernate"}[a]
	args := []string{verb, "--no-ask-password"}
	if force {
		args = append(args, "-i") // newer versions hold even root to inhibitors
	}
	if a == ActShutdown && reason != "" {
		args = append(args, "--message="+reason)
	}
	return args
}

// blockers names the inhibitors that forbid a in logind's ListInhibitors
// reply. "delay" ones only want a moment to prepare, which logind gives them.
func blockers(out []byte, a Action) ([]string, error) {
	var r struct {
		Type string
		Data [][][]any // the one result: a list of (what, who, why, mode, uid, pid)
	}
	if err := json.Unmarshal(out, &r); err != nil {
		return nil, err
	}
	if r.Type != "a(ssssuu)" || len(r.Data) != 1 {
		return nil, fmt.Errorf("unexpected inhibitor list from logind (type %q)", r.Type)
	}
	lock := "sleep"
	if a == ActShutdown {
		lock = "shutdown"
	}
	var who []string
	for _, in := range r.Data[0] {
		if len(in) != 6 {
			return nil, errors.New("unexpected inhibitor from logind")
		}
		what, mode := fmt.Sprint(in[0]), fmt.Sprint(in[3])
		// "block-weak" (systemd 257) is ignored for root, but it objects too.
		if strings.HasPrefix(mode, "block") && slices.Contains(strings.Split(what, ":"), lock) {
			who = append(who, fmt.Sprintf("%v (%v)", in[1], in[2]))
		}
	}
	return who, nil
}
