package connection

import (
	"context"
	"fmt"
	"net"
	"sort"
	"sync"
	"time"

	"dropzone/core/discovery"
	"dropzone/core/identity"
	"dropzone/core/protocol"
	"dropzone/core/security"
	"dropzone/core/transport"
)

const (
	PerAttemptTimeout = 3 * time.Second
	TotalDialBudget   = 5 * time.Second
	StaggerInterval   = 150 * time.Millisecond
)

// ConnectPeer probes candidate endpoints using Happy Eyeballs ordering and establishes a verified TLS 1.3 + HELLO session.
func ConnectPeer(ctx context.Context, id *identity.Identity, local security.LocalDeviceInfo, peer discovery.DeviceRecord) (*security.PeerSession, error) {
	if len(peer.Endpoints) == 0 {
		return nil, fmt.Errorf("%s: peer %s has no IP endpoints (BLE-only or isolated network)", protocol.ErrDeviceUnavailable, peer.Name)
	}

	ordered := rankEndpoints(peer.Endpoints)
	dialCtx, cancel := context.WithTimeout(ctx, TotalDialBudget)
	defer cancel()

	rawConn, err := happyEyeballsDial(dialCtx, ordered)
	if err != nil {
		return nil, fmt.Errorf("%s: dial %s failed: %w", protocol.ErrDeviceUnavailable, peer.Name, err)
	}

	expectedID := peer.DeviceID
	if len(expectedID) != 43 {
		expectedID = ""
	}
	return security.HandshakeInitiator(rawConn, id, local, expectedID, peer.Capabilities, 5*time.Second)
}

func happyEyeballsDial(ctx context.Context, endpoints []discovery.Endpoint) (net.Conn, error) {
	type dialRes struct {
		conn net.Conn
		err  error
	}

	resCh := make(chan dialRes, len(endpoints))
	var wg sync.WaitGroup
	dialer := &net.Dialer{Timeout: PerAttemptTimeout}

	for i, ep := range endpoints {
		if i > 0 {
			timer := time.NewTimer(StaggerInterval)
			select {
			case <-ctx.Done():
				timer.Stop()
				break
			case <-timer.C:
			case r := <-resCh:
				timer.Stop()
				if r.err == nil {
					return r.conn, nil
				}
			}
		}

		if ctx.Err() != nil {
			break
		}

		wg.Add(1)
		go func(target discovery.Endpoint) {
			defer wg.Done()
			addr := net.JoinHostPort(target.IP, fmt.Sprintf("%d", target.Port))
			conn, err := dialer.DialContext(ctx, "tcp", addr)
			if err == nil {
				transport.TuneTCPConn(conn)
			}
			select {
			case resCh <- dialRes{conn: conn, err: err}:
			default:
				if conn != nil {
					_ = conn.Close()
				}
			}
		}(ep)
	}

	go func() {
		wg.Wait()
		close(resCh)
	}()

	var lastErr error
	for r := range resCh {
		if r.err == nil {
			return r.conn, nil
		}
		lastErr = r.err
	}
	if lastErr == nil {
		lastErr = ctx.Err()
	}
	return nil, lastErr
}

func rankEndpoints(in []discovery.Endpoint) []discovery.Endpoint {
	out := append([]discovery.Endpoint(nil), in...)
	sort.SliceStable(out, func(i, j int) bool {
		return scoreIP(out[i].IP) > scoreIP(out[j].IP)
	})
	return out
}

func scoreIP(ipStr string) int {
	ip := net.ParseIP(ipStr)
	if ip == nil {
		return 0
	}
	if ip4 := ip.To4(); ip4 != nil {
		if ip4.IsPrivate() {
			return 100
		}
		if ip4.IsLinkLocalUnicast() {
			return 20
		}
		return 80
	}
	if ip.IsLinkLocalUnicast() {
		return 10
	}
	return 60
}
