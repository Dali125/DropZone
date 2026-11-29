package transport

import (
	"context"
	"net"
	"time"
)

// Transport abstracts stream connectivity so TCP, Wi-Fi Direct, Local Hotspot, or QUIC can plug in.
type Transport interface {
	Name() string
	Listen(ctx context.Context, addr string) (net.Listener, error)
	Dial(ctx context.Context, addr string, timeout time.Duration) (net.Conn, error)
}

// TCPTransport implements the v1 primary local-network TCP transport.
type TCPTransport struct {
	KeepAlivePeriod time.Duration
}

func NewTCPTransport() *TCPTransport {
	return &TCPTransport{
		KeepAlivePeriod: 15 * time.Second,
	}
}

func (t *TCPTransport) Name() string {
	return "tcp"
}

func (t *TCPTransport) Listen(ctx context.Context, addr string) (net.Listener, error) {
	lc := net.ListenConfig{
		KeepAlive: t.KeepAlivePeriod,
	}
	return lc.Listen(ctx, "tcp", addr)
}

func (t *TCPTransport) Dial(ctx context.Context, addr string, timeout time.Duration) (net.Conn, error) {
	d := net.Dialer{
		Timeout:   timeout,
		KeepAlive: t.KeepAlivePeriod,
	}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
	}
	return conn, nil
}
