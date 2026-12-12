// Package osession lists the interactive (login) sessions on this machine
// and finds the session a process belongs to. The system daemon uses it to
// accept a session agent only for its own session, to start agents (Windows)
// and to tell an agent that crashed from one whose session ended.
package osession

// Info is one interactive session with a user logged in.
type Info struct {
	ID      string // OS session id: Windows session number, logind id, "console" on macOS
	User    string
	UID     int  // unix uid; -1 on Windows
	Remote  bool // RDP, ssh -X, …
	Console bool // on the local console / seat0
}

// List returns the active interactive sessions.
func List() []Info { return list() }

// OfPID returns the session a process runs in, if it is an interactive one.
func OfPID(pid int) (Info, bool) {
	id, ok := idOfPID(pid)
	if !ok {
		return Info{}, false
	}
	for _, s := range List() {
		if s.ID == id {
			return s, true
		}
	}
	return Info{}, false
}

// Alive reports whether session id still exists with a user logged in.
func Alive(id string) bool {
	for _, s := range List() {
		if s.ID == id {
			return true
		}
	}
	return false
}
