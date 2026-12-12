package ipc

// Peer is the process on the other end of a connection, as the OS reports
// it (never as that process claims). Works from either side: the daemon
// learns who called, a client learns who is serving.
type Peer struct {
	PID   int  // 0 = unknown
	UID   int  // unix; -1 on Windows or unknown
	Admin bool // root, SYSTEM or an elevated administrator
	// System: root, or on Windows the LocalSystem account itself.
	System bool
}
