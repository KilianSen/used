package daemon

import (
	"context"
	"net"

	"github.com/KilianSen/used/internal/ipc"
	"github.com/KilianSen/used/internal/osession"
)

// Peer is the process on the other end of an API connection, as the OS
// reports it (never as the client claims).
type Peer = ipc.Peer

type peerKey struct{}

// conn is what we learn about a connection when it's accepted. The session
// is looked up then, while the client process certainly still holds its
// PID, not on later requests (a PID can be reused once the client exits).
type conn struct {
	peer      Peer
	session   osession.Info
	inSession bool
	remote    bool        // over TCP: no peer, but a token
	token     string      // its name
	valid     func() bool // it still is (not revoked)
}

func withPeer(ctx context.Context, c net.Conn) context.Context {
	p := ipc.PeerOf(c)
	ci := conn{peer: p}
	if p.PID > 0 {
		ci.session, ci.inSession = osession.OfPID(p.PID)
	}
	return context.WithValue(ctx, peerKey{}, ci)
}

func connFrom(ctx context.Context) conn {
	c, ok := ctx.Value(peerKey{}).(conn)
	if !ok {
		return conn{peer: Peer{UID: -1}}
	}
	return c
}

func peerFrom(ctx context.Context) Peer { return connFrom(ctx).peer }

// sessionFrom: the login session the caller runs in, if any; on unix only
// if it runs as that session's user.
func sessionFrom(ctx context.Context) (osession.Info, bool) {
	c := connFrom(ctx)
	if !c.inSession || c.session.UID >= 0 && c.peer.UID != c.session.UID {
		return osession.Info{}, false
	}
	return c.session, true
}

func peerPID(ctx context.Context) int { return peerFrom(ctx).PID }
