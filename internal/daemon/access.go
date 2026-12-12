package daemon

import (
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/KilianSen/used/internal/config"
	"github.com/KilianSen/used/internal/osession"
)

// Access control for the system daemon, whose endpoint every local user can
// reach (DESIGN.md §6.6). Reading (status, events, history, explain) is open.
// Changing things needs one of:
//
//   - root / SYSTEM / an elevated administrator (from the OS, per connection);
//   - the token in config.TokenPath() (readable by admins only), sent as
//     "Authorization: Bearer …": for schedulers running as service accounts;
//   - for overrides: being in an interactive session (a hold or release is
//     "I'm here / I'm off");
//   - for workloads: workloads.allow_user_leases, and then only for the
//     caller's own process.
//
// The per-user daemon's socket is private to its user, so it checks nothing.

// loadToken reads the token, creating it on first start.
func loadToken() (string, error) {
	path := config.TokenPath()
	if b, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(b))) >= 32 {
		return strings.TrimSpace(string(b)), nil
	}
	tok := strings.ToLower(rand.Text() + rand.Text())
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		return "", err
	}
	if err := restrictToAdmins(path); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return tok, nil
}

func (d *Daemon) privileged(r *http.Request) bool {
	if peerFrom(r.Context()).Admin {
		return true
	}
	got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return ok && d.token != "" && subtle.ConstantTimeCompare([]byte(got), []byte(d.token)) == 1
}

// mayOverride: privileged, or a process in an interactive session (on unix
// running as that session's user).
func (d *Daemon) mayOverride(r *http.Request) error {
	if !d.cfg.System || d.privileged(r) {
		return nil
	}
	p := peerFrom(r.Context())
	if s, ok := osession.OfPID(p.PID); ok && (s.UID < 0 || s.UID == p.UID) {
		return nil
	}
	return errors.New("hold/release needs a login session on this machine, admin/root, or the token in " + config.TokenPath())
}

// mayLease: privileged, or allow_user_leases for the caller's own PID.
func (d *Daemon) mayLease(r *http.Request, pid int) error {
	if !d.cfg.System || d.privileged(r) {
		return nil
	}
	if !d.cfg.Workloads.AllowUserLeases {
		return errors.New("registering workloads needs admin/root, the token in " + config.TokenPath() +
			", or workloads.allow_user_leases = true")
	}
	if p := peerFrom(r.Context()); p.PID == 0 || pid != p.PID {
		return errors.New("without admin rights a process may only register itself")
	}
	return nil
}
