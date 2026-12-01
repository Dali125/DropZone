package transport

import (
	"net"
	"time"
)

// SocketBufferBytes is the requested SO_SNDBUF/SO_RCVBUF for transfer sockets.
// Larger buffers let the sender keep the wire busy while the receiver is
// verifying/writing a chunk, which matters most on Wi-Fi where the
// bandwidth-delay product is far larger than on loopback.
const SocketBufferBytes = 1 << 20

// TuneTCPConn applies the same socket settings to both dialled and accepted
// connections. Previously only the listener side got keepalive and the real
// outbound dial path left Nagle enabled with default socket buffers.
func TuneTCPConn(conn net.Conn) {
	tc, ok := conn.(*net.TCPConn)
	if !ok {
		return
	}
	_ = tc.SetNoDelay(true)
	_ = tc.SetKeepAlive(true)
	_ = tc.SetKeepAlivePeriod(15 * time.Second)
	_ = tc.SetWriteBuffer(SocketBufferBytes)
	_ = tc.SetReadBuffer(SocketBufferBytes)
}
