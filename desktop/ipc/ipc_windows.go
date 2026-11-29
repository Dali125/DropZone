//go:build windows

package ipc

import (
	"fmt"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"sync"
	"syscall"
	"unsafe"
)

var (
	kernel32                          = syscall.NewLazyDLL("kernel32.dll")
	advapi32                          = syscall.NewLazyDLL("advapi32.dll")
	procCreateNamedPipeW              = kernel32.NewProc("CreateNamedPipeW")
	procConnectNamedPipe              = kernel32.NewProc("ConnectNamedPipe")
	procWaitNamedPipeW                = kernel32.NewProc("WaitNamedPipeW")
	procCreateEventW                  = kernel32.NewProc("CreateEventW")
	procGetOverlappedResult           = kernel32.NewProc("GetOverlappedResult")
	procCancelIoEx                    = kernel32.NewProc("CancelIoEx")
	procLocalFree                     = kernel32.NewProc("LocalFree")
	procConvertStringSecurityDescToSD = advapi32.NewProc("ConvertStringSecurityDescriptorToSecurityDescriptorW")
)

const (
	pipeAccessDuplex  = 0x00000003
	fileFlagOverlapped = 0x40000000
	pipeTypeByte      = 0x00000000
	pipeReadModeByte  = 0x00000000
	pipeWait          = 0x00000000
	pipeUnlimitedInst = 255
	errorPipeConnected = 535
	sddlRevision1     = 1
)

type securityAttributes struct {
	nLength              uint32
	lpSecurityDescriptor uintptr
	bInheritHandle       uint32
}

// DefaultEndpoint returns the Windows Named Pipe path and token file path scoped to the current user SID.
func DefaultEndpoint() (pipePath string, tokenPath string, err error) {
	u, err := user.Current()
	if err != nil {
		return "", "", err
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return "", "", err
	}
	return `\\.\pipe\DropZone.Daemon.` + u.Uid, filepath.Join(cacheDir, "DropZone", "ipc.token"), nil
}

type NamedPipeListener struct {
	pipePath string
	sddl     string
	mu       sync.Mutex
	pending  syscall.Handle
	closed   bool
}

func Listen(pipePath string) (*NamedPipeListener, error) {
	u, err := user.Current()
	if err != nil {
		return nil, err
	}
	sddl := fmt.Sprintf("D:(A;;GA;;;SY)(A;;GA;;;%s)", u.Uid)
	l := &NamedPipeListener{pipePath: pipePath, sddl: sddl}
	h, err := l.createPipeInstance()
	if err != nil {
		return nil, err
	}
	l.pending = h
	return l, nil
}

func (l *NamedPipeListener) createPipeInstance() (syscall.Handle, error) {
	var sd uintptr
	sddlPtr, err := syscall.UTF16PtrFromString(l.sddl)
	if err != nil {
		return syscall.InvalidHandle, err
	}
	r1, _, callErr := procConvertStringSecurityDescToSD.Call(
		uintptr(unsafe.Pointer(sddlPtr)),
		sddlRevision1,
		uintptr(unsafe.Pointer(&sd)),
		0,
	)
	if r1 == 0 {
		return syscall.InvalidHandle, fmt.Errorf("ipc: SDDL conversion failed: %w", callErr)
	}
	defer procLocalFree.Call(sd)

	sa := securityAttributes{
		nLength:              uint32(unsafe.Sizeof(securityAttributes{})),
		lpSecurityDescriptor: sd,
	}
	namePtr, err := syscall.UTF16PtrFromString(l.pipePath)
	if err != nil {
		return syscall.InvalidHandle, err
	}

	handle, _, callErr := procCreateNamedPipeW.Call(
		uintptr(unsafe.Pointer(namePtr)),
		pipeAccessDuplex|fileFlagOverlapped,
		pipeTypeByte|pipeReadModeByte|pipeWait,
		pipeUnlimitedInst,
		64*1024,
		64*1024,
		0,
		uintptr(unsafe.Pointer(&sa)),
	)
	h := syscall.Handle(handle)
	if h == syscall.InvalidHandle {
		return syscall.InvalidHandle, fmt.Errorf("ipc: CreateNamedPipeW %s: %w", l.pipePath, callErr)
	}
	return h, nil
}

func (l *NamedPipeListener) Accept() (io.ReadWriteCloser, error) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, io.EOF
	}
	h := l.pending
	l.pending = 0
	l.mu.Unlock()

	if h == 0 {
		var err error
		h, err = l.createPipeInstance()
		if err != nil {
			return nil, err
		}
	}

	ev, err := createManualResetEvent()
	if err != nil {
		_ = syscall.CloseHandle(h)
		return nil, err
	}
	defer func() { _ = syscall.CloseHandle(ev) }()

	ov := syscall.Overlapped{HEvent: ev}
	ok, _, connErr := procConnectNamedPipe.Call(uintptr(h), uintptr(unsafe.Pointer(&ov)))
	if ok == 0 {
		switch connErr {
		case syscall.Errno(errorPipeConnected):
			// Client already connected between CreateNamedPipeW and ConnectNamedPipe
		case syscall.ERROR_IO_PENDING:
			var unused uint32
			r1, _, ovErr := procGetOverlappedResult.Call(uintptr(h), uintptr(unsafe.Pointer(&ov)), uintptr(unsafe.Pointer(&unused)), 1)
			if r1 == 0 {
				_ = syscall.CloseHandle(h)
				return nil, fmt.Errorf("ipc: ConnectNamedPipe overlapped: %w", ovErr)
			}
		default:
			_ = syscall.CloseHandle(h)
			return nil, fmt.Errorf("ipc: ConnectNamedPipe: %w", connErr)
		}
	}

	l.mu.Lock()
	closed := l.closed
	l.mu.Unlock()
	if closed {
		_ = syscall.CloseHandle(h)
		return nil, io.EOF
	}

	if next, err := l.createPipeInstance(); err == nil {
		l.mu.Lock()
		if !l.closed {
			l.pending = next
		} else {
			_ = syscall.CloseHandle(next)
		}
		l.mu.Unlock()
	}
	return &pipeConn{h: h}, nil
}

func (l *NamedPipeListener) Close() error {
	l.mu.Lock()
	l.closed = true
	pending := l.pending
	l.pending = 0
	l.mu.Unlock()
	if pending != 0 {
		_ = syscall.CloseHandle(pending)
	}
	if c, err := Dial(l.pipePath); err == nil {
		_ = c.Close()
	}
	return nil
}

// Dial connects as a client to a Windows Named Pipe with FILE_FLAG_OVERLAPPED for full-duplex concurrency.
func Dial(pipePath string) (io.ReadWriteCloser, error) {
	namePtr, err := syscall.UTF16PtrFromString(pipePath)
	if err != nil {
		return nil, err
	}
	_, _, _ = procWaitNamedPipeW.Call(uintptr(unsafe.Pointer(namePtr)), 2000)
	h, err := syscall.CreateFile(
		namePtr,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0,
		nil,
		syscall.OPEN_EXISTING,
		fileFlagOverlapped,
		0,
	)
	if err != nil {
		return nil, err
	}
	return &pipeConn{h: h}, nil
}

type pipeConn struct {
	mu      sync.Mutex
	readMu  sync.Mutex
	writeMu sync.Mutex
	h       syscall.Handle
	closed  bool
}

func (p *pipeConn) Read(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	p.readMu.Lock()
	defer p.readMu.Unlock()

	ev, err := createManualResetEvent()
	if err != nil {
		return 0, err
	}
	defer func() { _ = syscall.CloseHandle(ev) }()

	ov := syscall.Overlapped{HEvent: ev}
	var done uint32
	err = syscall.ReadFile(p.h, b, &done, &ov)
	if err == syscall.ERROR_IO_PENDING {
		r1, _, ovErr := procGetOverlappedResult.Call(uintptr(p.h), uintptr(unsafe.Pointer(&ov)), uintptr(unsafe.Pointer(&done)), 1)
		if r1 == 0 {
			return 0, ovErr
		}
		err = nil
	}
	if err != nil {
		return 0, err
	}
	if done == 0 {
		return 0, io.EOF
	}
	return int(done), nil
}

func (p *pipeConn) Write(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	p.writeMu.Lock()
	defer p.writeMu.Unlock()

	ev, err := createManualResetEvent()
	if err != nil {
		return 0, err
	}
	defer func() { _ = syscall.CloseHandle(ev) }()

	ov := syscall.Overlapped{HEvent: ev}
	var done uint32
	err = syscall.WriteFile(p.h, b, &done, &ov)
	if err == syscall.ERROR_IO_PENDING {
		r1, _, ovErr := procGetOverlappedResult.Call(uintptr(p.h), uintptr(unsafe.Pointer(&ov)), uintptr(unsafe.Pointer(&done)), 1)
		if r1 == 0 {
			return 0, ovErr
		}
		err = nil
	}
	if err != nil {
		return 0, err
	}
	return int(done), nil
}

func (p *pipeConn) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	_, _, _ = procCancelIoEx.Call(uintptr(p.h), 0)
	return syscall.CloseHandle(p.h)
}

func createManualResetEvent() (syscall.Handle, error) {
	r1, _, err := procCreateEventW.Call(0, 1, 0, 0)
	if r1 == 0 {
		return 0, err
	}
	return syscall.Handle(r1), nil
}
