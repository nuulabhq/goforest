//go:build unix

package fastengine

import (
	"io"
	"net"
	"syscall"
)

// socket reads the first bytes of a message without holding a buffer while it
// waits for them. It makes the same system calls as net.Conn.Read.
type socket struct {
	raw    syscall.RawConn
	try    func(fd uintptr) bool // bound once, to keep reads free of allocations
	server *server
	large  bool
	in     *[]byte
	n      int
	err    error
}

// newSocket returns nil for any other type. A wrapper can expose the methods of
// the socket under it, and reading that directly would bypass the wrapper.
func newSocket(s *server, c net.Conn) *socket {
	var raw syscall.RawConn
	var err error
	switch c := c.(type) {
	case *net.TCPConn:
		raw, err = c.SyscallConn()
	case *net.UnixConn:
		raw, err = c.SyscallConn()
	default:
		return nil
	}
	if err != nil {
		return nil
	}
	k := &socket{raw: raw, server: s}
	k.try = k.attempt
	return k
}

// attempt returns false to wait until the socket is readable. The runtime calls
// it again then, under the deadline of the connection.
func (k *socket) attempt(fd uintptr) bool {
	in := k.server.getBuffer(k.large)
	for {
		n, err := syscall.Read(int(fd), *in)
		switch {
		case err == syscall.EINTR:
			continue
		case err == nil && n > 0:
			k.in, k.n = in, n
			return true
		}
		k.server.putBuffer(in)
		if err == syscall.EAGAIN {
			return false
		}
		if k.err = err; err == nil {
			k.err = io.EOF
		}
		return true
	}
}

// read returns a buffer holding n bytes, or an error and no buffer.
func (k *socket) read(large bool) (in *[]byte, n int, err error) {
	k.large, k.in, k.n, k.err = large, nil, 0, nil
	if err = k.raw.Read(k.try); err == nil {
		err = k.err
	}
	in, k.in = k.in, nil
	return in, k.n, err
}
