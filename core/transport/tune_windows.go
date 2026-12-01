//go:build windows

package transport

import "syscall"

// ListenControl configures socket buffers on listening sockets before listen()
// so accepted connections negotiate full TCP window scaling during SYN-ACK.
func ListenControl(network, address string, c syscall.RawConn) error {
	_ = c.Control(func(fd uintptr) {
		_ = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, SocketBufferBytes)
		_ = syscall.SetsockoptInt(syscall.Handle(fd), syscall.SOL_SOCKET, syscall.SO_SNDBUF, SocketBufferBytes)
	})
	return nil
}
