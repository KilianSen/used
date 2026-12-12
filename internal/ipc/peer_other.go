//go:build !linux && !darwin && !windows

package ipc

import "net"

func PeerOf(net.Conn) Peer { return Peer{UID: -1} }

func ServerOf(net.Conn) Peer { return Peer{UID: -1} }
