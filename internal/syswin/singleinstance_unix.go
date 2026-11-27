//go:build !windows

package syswin

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// SingleInstanceGuard holds the OS-level flock and local wakeup listener for the desktop process.
type SingleInstanceGuard struct {
	lockFile *os.File
	ln       net.Listener
	addrPath string
	once     sync.Once
}

var (
	unixActivateMu      sync.RWMutex
	unixActivateHandler func()
)

// Release closes the wakeup listener and releases the kernel file lock.
func (g *SingleInstanceGuard) Release() {
	if g == nil {
		return
	}
	g.once.Do(func() {
		if g.ln != nil {
			_ = g.ln.Close()
		}
		if g.addrPath != "" {
			_ = os.Remove(g.addrPath)
		}
		if g.lockFile != nil {
			_ = syscall.Flock(int(g.lockFile.Fd()), syscall.LOCK_UN)
			_ = g.lockFile.Close()
		}
	})
}

// AcquireDesktopSingleInstance attempts to acquire a non-blocking exclusive flock in lockDir.
// When another desktop instance already holds the lock, it sends a wakeup ping to bring the existing
// window to the foreground and returns (nil, false, nil).
func AcquireDesktopSingleInstance(lockDir string, onActivate func()) (*SingleInstanceGuard, bool, error) {
	dir := strings.TrimSpace(lockDir)
	if dir == "" {
		dir = os.TempDir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, false, err
	}

	lockPath := filepath.Join(dir, "singtail-desktop.lock")
	addrPath := filepath.Join(dir, "singtail-desktop.wakeup")

	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}

	if flockErr := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); flockErr != nil {
		_ = f.Close()
		if errors.Is(flockErr, syscall.EWOULDBLOCK) || errors.Is(flockErr, syscall.EAGAIN) {
			notifyExistingUnixInstance(addrPath)
			return nil, false, nil
		}
		return nil, false, flockErr
	}

	SetSingleInstanceActivateHandler(onActivate)

	ln, listenErr := net.Listen("tcp", "127.0.0.1:0")
	if listenErr == nil {
		_ = os.WriteFile(addrPath, []byte(ln.Addr().String()), 0o600)
		go acceptWakeupPings(ln)
	}

	return &SingleInstanceGuard{
		lockFile: f,
		ln:       ln,
		addrPath: addrPath,
	}, true, nil
}

func acquireSingleInstanceForTest(lockDir string, onActivate func()) (*SingleInstanceGuard, bool, error) {
	return AcquireDesktopSingleInstance(lockDir, onActivate)
}

// SetSingleInstanceActivateHandler updates the callback invoked when a second launch sends a wakeup ping.
func SetSingleInstanceActivateHandler(onActivate func()) {
	unixActivateMu.Lock()
	unixActivateHandler = onActivate
	unixActivateMu.Unlock()
}

func acceptWakeupPings(ln net.Listener) {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_ = conn.Close()
		unixActivateMu.RLock()
		cb := unixActivateHandler
		unixActivateMu.RUnlock()
		if cb != nil {
			go cb()
		}
	}
}

func notifyExistingUnixInstance(addrPath string) {
	raw, err := os.ReadFile(addrPath)
	if err != nil {
		return
	}
	addr := strings.TrimSpace(string(raw))
	if addr == "" {
		return
	}
	conn, err := net.DialTimeout("tcp", addr, 400*time.Millisecond)
	if err == nil {
		_ = conn.Close()
	}
}
