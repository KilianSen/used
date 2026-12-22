// Package sense reads raw presence signals from the OS: how long since the
// last trusted input, whether the session is locked, and supporting evidence
// (fullscreen apps, display-sleep assertions, …) attributed to a PID.
//
// It only observes. Interpreting the signals is the job of package presence.
package sense

import "time"

// Input sources, from most to least trustworthy.
const (
	SourceHID        = "hid"        // physical devices only; synthetic input filtered
	SourceCompositor = "compositor" // display server idle counter
	SourceX11        = "x11"        // X11 screensaver ext; counts XTEST input
	SourceOS         = "os_idle"    // OS idle counter; counts injected input
	SourceLogind     = "logind"     // coarse IdleHint from the session manager
	SourceSession    = "session"    // only logon/unlock times (Windows service without an agent)
	SourceSSH        = "ssh"        // typing in a remote shell
	SourceNone       = "none"       // no usable input source
)

// Evidence kinds.
const (
	KindFullscreen = "fullscreen" // fullscreen / exclusive 3D / presentation
	KindAssertion  = "assertion"  // app keeps the display awake (video, call, …)
	KindAudio      = "audio"
	KindCamera     = "camera_mic"
	KindForeground = "foreground" // the app in front is busy
	KindDevice     = "device"     // something was just plugged in
	KindBluetooth  = "bluetooth"  // a Bluetooth device (phone, headset, …) just connected
)

// Evidence is a sign that someone may still be using the machine without
// touching it. PID 0 means the OS could not tell us who caused it.
type Evidence struct {
	Kind   string `json:"kind"`
	PID    int    `json:"pid,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Reading is one observation of the local session. Session agents send it
// to the system daemon as JSON.
type Reading struct {
	At     time.Time     `json:"at"`
	Idle   time.Duration `json:"idle_ns"` // time since last trusted input
	Source string        `json:"source"`  // one of the Source* constants
	Locked bool          `json:"locked"`  // locked, switched away, or otherwise not at the console
	Remote bool          `json:"remote"`  // session is driven remotely (RDP, …)
	// NoSession: nobody is logged in (login screen). Only the system
	// daemon can see this; a per-user probe always runs inside a session.
	NoSession bool       `json:"no_session,omitempty"`
	Evidence  []Evidence `json:"evidence,omitempty"`

	Input   *Input `json:"input,omitempty"`   // nil = this source doesn't tell
	Display string `json:"display,omitempty"` // on | off, "" = not known
	Lid     string `json:"lid,omitempty"`     // open | closed, "" = none or not known
	// Terminal is when someone last typed in a remote shell (SSH). A shell
	// without typing, or a command run over SSH, doesn't show up.
	Terminal *time.Time `json:"terminal,omitempty"`
	// Shell is when the newest remote shell was opened. Its first seconds of
	// typing can't be told from what programs read by themselves.
	Shell *time.Time `json:"shell,omitempty"`
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func openClosed(open bool) string {
	if open {
		return "open"
	}
	return "closed"
}

// Options tune what a probe is allowed to use.
type Options struct {
	// RawInput lets the Linux probe read /dev/input directly (needs the
	// `input` group) to get hardware-only idle time.
	RawInput bool

	// System selects the probe for the system daemon: it runs outside any
	// user session (root / LocalSystem), from boot.
	System bool

	// LogonIsInput: whether a console logon counts as input where the
	// system probe can't see input itself (Windows): "auto" (unless it was
	// an automatic logon right after boot), "always" or "never".
	LogonIsInput string
}

// New returns the probe for the current OS.
func New(o Options) (Probe, error) {
	if o.System {
		return newSystemProbe(o)
	}
	return newProbe(o)
}

// Probe produces readings. Implementations are per OS.
type Probe interface {
	Read() (Reading, error)
	Close() error
}
