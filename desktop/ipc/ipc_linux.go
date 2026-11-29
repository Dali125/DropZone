//go:build linux

package ipc

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"syscall"
)

func DefaultEndpoint() (socketPath string, tokenPath string, err error) {
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		runtimeDir = fmt.Sprintf("/tmp/dropzone-%d", os.Getuid())
	} else {
		runtimeDir = filepath.Join(runtimeDir, "dropzone")
	}
	return filepath.Join(runtimeDir, "daemon.sock"), filepath.Join(runtimeDir, "ipc.token"), nil
}

type UnixListener struct {
	ln       *net.UnixListener
	sockPath string
	uid      uint32
}

func Listen(sockPath string) (*UnixListener, error) {
	dir := filepath.Dir(sockPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	_ = os.Chmod(dir, 0o700)
	_ = os.Remove(sockPath)

	addr := &net.UnixAddr{Name: sockPath, Net: "unix"}
	ln, err := net.ListenUnix("unix", addr)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(sockPath, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return &UnixListener{
		ln:       ln,
		sockPath: sockPath,
		uid:      uint32(os.Getuid()),
	}, nil
}

func (l *UnixListener) Accept() (io.ReadWriteCloser, error) {
	for {
		conn, err := l.ln.AcceptUnix()
		if err != nil {
			return nil, err
		}
		if err := l.verifyPeerUID(conn); err != nil {
			_ = conn.Close()
			continue
		}
		return conn, nil
	}
}

func (l *UnixListener) verifyPeerUID(conn *net.UnixConn) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var ucred *syscall.Ucred
	var sockErr error
	ctrlErr := raw.Control(func(fd uintptr) {
		ucred, sockErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	})
	if ctrlErr != nil {
		return ctrlErr
	}
	if sockErr != nil {
		return sockErr
	}
	if ucred.Uid != l.uid {
		return fmt.Errorf("%w: peer uid %d != %d", ErrUnauthorized, ucred.Uid, l.uid)
	}
	return nil
}

func (l *UnixListener) Close() error {
	err := l.ln.Close()
	_ = os.Remove(l.sockPath)
	return err
}

func Dial(sockPath string) (io.ReadWriteCloser, error) {
	return net.DialUnix("unix", nil, &net.UnixAddr{Name: sockPath, Net: "unix"})
}
