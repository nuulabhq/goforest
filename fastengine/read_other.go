//go:build !unix

package fastengine

import "net"

// socket is unavailable here, so a waiting connection keeps its read buffer.
type socket struct{}

func newSocket(*server, net.Conn) *socket { return nil }

func (*socket) read(bool) (*[]byte, int, error) { panic("fastengine: no raw sockets") }
