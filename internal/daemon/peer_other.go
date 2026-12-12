//go:build !linux && !darwin && !windows

package daemon

import "net"

func peerOf(net.Conn) Peer { return Peer{UID: -1} }
