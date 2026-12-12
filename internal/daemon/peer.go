package daemon

import (
	"context"
	"net"
)

// Peer is the process on the other end of an API connection, as the OS
// reports it (never as the client claims).
type Peer struct {
	PID   int  // 0 = unknown
	UID   int  // unix; -1 on Windows or unknown
	Admin bool // root, SYSTEM or an elevated administrator
}

type peerKey struct{}

func withPeer(ctx context.Context, c net.Conn) context.Context {
	return context.WithValue(ctx, peerKey{}, peerOf(c))
}

func peerFrom(ctx context.Context) Peer {
	p, ok := ctx.Value(peerKey{}).(Peer)
	if !ok {
		return Peer{UID: -1}
	}
	return p
}

func peerPID(ctx context.Context) int { return peerFrom(ctx).PID }
