//go:build windows

package syswin

import (
	"errors"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	singleInstanceMutexName = "Local\\SingTailDesktopSingleInstance"
	asfwAny                 = ^uint32(0)
)

var (
	procFindWindowW               = user32.NewProc("FindWindowW")
	procAllowSetForegroundWindow  = user32.NewProc("AllowSetForegroundWindow")
	singleInstanceActivateMu      sync.RWMutex
	singleInstanceActivateHandler func()
)

// SingleInstanceGuard holds the OS-level single-instance lock for the lifetime of the desktop process.
type SingleInstanceGuard struct {
	handle windows.Handle
	once   sync.Once
}

// Release frees the underlying OS mutex handle.
func (g *SingleInstanceGuard) Release() {
	if g == nil {
		return
	}
	g.once.Do(func() {
		if g.handle != 0 {
			_ = windows.CloseHandle(g.handle)
			g.handle = 0
		}
	})
}

// AcquireDesktopSingleInstance attempts to claim the per-session desktop mutex.
// If another SingTail desktop instance is already running, it signals the existing instance
// to restore its main window to the foreground and returns (nil, false, nil).
func AcquireDesktopSingleInstance(_ string, onActivate func()) (*SingleInstanceGuard, bool, error) {
	return acquireNamedMutex(singleInstanceMutexName, onActivate, true)
}

func acquireSingleInstanceForTest(_ string, onActivate func()) (*SingleInstanceGuard, bool, error) {
	return acquireNamedMutex("Local\\SingTailUnitTestSingleInstance", onActivate, false)
}

func acquireNamedMutex(mutexName string, onActivate func(), notifyTray bool) (*SingleInstanceGuard, bool, error) {
	namePtr, err := windows.UTF16PtrFromString(mutexName)
	if err != nil {
		return nil, false, err
	}

	h, createErr := windows.CreateMutex(nil, false, namePtr)
	if h == 0 {
		return nil, false, createErr
	}

	if errors.Is(createErr, windows.ERROR_ALREADY_EXISTS) {
		_ = windows.CloseHandle(h)
		if notifyTray {
			notifyExistingWindowsInstance()
		} else {
			singleInstanceActivateMu.RLock()
			cb := singleInstanceActivateHandler
			singleInstanceActivateMu.RUnlock()
			if cb != nil {
				go cb()
			}
		}
		return nil, false, nil
	}

	SetSingleInstanceActivateHandler(onActivate)
	return &SingleInstanceGuard{handle: h}, true, nil
}

// SetSingleInstanceActivateHandler updates the callback invoked when a second launch attempts to start.
func SetSingleInstanceActivateHandler(onActivate func()) {
	singleInstanceActivateMu.Lock()
	singleInstanceActivateHandler = onActivate
	singleInstanceActivateMu.Unlock()
}

func notifyExistingWindowsInstance() {
	procAllowSetForegroundWindow.Call(uintptr(asfwAny))
	classPtr, err := windows.UTF16PtrFromString("SingTailTrayWindowClass")
	if err != nil {
		return
	}
	titlePtr, err := windows.UTF16PtrFromString("SingTailTray")
	if err != nil {
		return
	}
	hwnd, _, _ := procFindWindowW.Call(
		uintptr(unsafe.Pointer(classPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
	)
	if hwnd != 0 {
		procPostMessageW.Call(hwnd, wmTrayCallback, 0, wmLButtonUp)
	}
}
