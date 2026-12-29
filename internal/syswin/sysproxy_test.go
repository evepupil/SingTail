package syswin

import (
	"os"
	"path/filepath"
	"testing"
)

type fakeSystemProxyBackend struct {
	current      SystemProxySnapshot
	applyCalls   int
	restoreCalls int
}

func (f *fakeSystemProxyBackend) Read() (SystemProxySnapshot, error) {
	return f.current, nil
}

func (f *fakeSystemProxyBackend) Apply(server string, bypass string) error {
	f.applyCalls++
	f.current = SystemProxySnapshot{
		Enabled:  true,
		Server:   server,
		Override: bypass,
	}
	return nil
}

func (f *fakeSystemProxyBackend) Restore(prev SystemProxySnapshot) error {
	f.restoreCalls++
	f.current = prev
	return nil
}

func TestSystemProxyManagerApplyIdempotentAndRestore(t *testing.T) {
	backupPath := filepath.Join(t.TempDir(), "sysproxy-backup.json")
	backend := &fakeSystemProxyBackend{
		current: SystemProxySnapshot{
			Enabled:  false,
			Server:   "",
			Override: "existing.local",
		},
	}

	mgr := NewSystemProxyManagerWithBackend(backupPath, backend)

	// Enable system proxy on default mixed port.
	if err := mgr.Sync(true, "127.0.0.1:17899"); err != nil {
		t.Fatalf("Sync(enable) error = %v", err)
	}
	if !backend.current.Enabled || backend.current.Server != "127.0.0.1:17899" || backend.current.Override != DefaultSystemProxyBypass {
		t.Fatalf("unexpected proxy state after apply: %+v", backend.current)
	}
	if backend.applyCalls != 1 {
		t.Fatalf("expected 1 apply call, got %d", backend.applyCalls)
	}

	// Second identical sync is a no-op.
	if err := mgr.Sync(true, "127.0.0.1:17899"); err != nil {
		t.Fatalf("Sync(idempotent) error = %v", err)
	}
	if backend.applyCalls != 1 {
		t.Fatalf("expected idempotent sync to skip re-apply, got %d calls", backend.applyCalls)
	}

	// Changing port while enabled updates proxy server without clobbering original backup.
	if err := mgr.Sync(true, "127.0.0.1:18900"); err != nil {
		t.Fatalf("Sync(port change) error = %v", err)
	}
	if !backend.current.Enabled || backend.current.Server != "127.0.0.1:18900" {
		t.Fatalf("expected proxy switched to 127.0.0.1:18900, got %+v", backend.current)
	}

	// Disabling restores the original disabled state and removes backup file.
	if err := mgr.Sync(false, "127.0.0.1:18900"); err != nil {
		t.Fatalf("Sync(disable) error = %v", err)
	}
	if backend.current.Enabled || backend.current.Server != "" || backend.current.Override != "existing.local" {
		t.Fatalf("expected original proxy snapshot restored, got %+v", backend.current)
	}
	if _, err := os.Stat(backupPath); !os.IsNotExist(err) {
		t.Fatalf("expected backup file removed after restore, stat err=%v", err)
	}
}

func TestSystemProxyManagerPreservesPriorThirdPartyProxyAndPoliteRestore(t *testing.T) {
	backupPath := filepath.Join(t.TempDir(), "sysproxy-backup.json")
	priorClash := SystemProxySnapshot{
		Enabled:  true,
		Server:   "127.0.0.1:7897",
		Override: "localhost;127.*",
	}
	backend := &fakeSystemProxyBackend{current: priorClash}
	mgr := NewSystemProxyManagerWithBackend(backupPath, backend)

	// Take over from Clash, then restore back to Clash.
	if err := mgr.Sync(true, "127.0.0.1:17899"); err != nil {
		t.Fatalf("Sync(enable) error = %v", err)
	}
	if backend.current.Server != "127.0.0.1:17899" {
		t.Fatalf("expected SingTail proxy active, got %+v", backend.current)
	}
	if err := mgr.Sync(false, "127.0.0.1:17899"); err != nil {
		t.Fatalf("Sync(disable) error = %v", err)
	}
	if backend.current != priorClash {
		t.Fatalf("expected prior Clash proxy restored, got %+v want %+v", backend.current, priorClash)
	}

	// Polite restore: if another app took over the system proxy while SingTail was running,
	// turning off SingTail must NOT overwrite that other app's proxy.
	backend.current = SystemProxySnapshot{Enabled: false}
	if err := mgr.Sync(true, "127.0.0.1:17899"); err != nil {
		t.Fatalf("Sync(enable 2) error = %v", err)
	}
	externalProxy := SystemProxySnapshot{Enabled: true, Server: "127.0.0.1:7890", Override: "custom"}
	backend.current = externalProxy
	beforeRestoreCalls := backend.restoreCalls

	if err := mgr.Sync(false, "127.0.0.1:17899"); err != nil {
		t.Fatalf("Sync(polite disable) error = %v", err)
	}
	if backend.restoreCalls != beforeRestoreCalls || backend.current != externalProxy {
		t.Fatalf("polite restore unexpectedly modified external proxy: %+v", backend.current)
	}
}

func TestSystemProxyManagerCrashRecoveryFromBackupFile(t *testing.T) {
	backupPath := filepath.Join(t.TempDir(), "sysproxy-backup.json")
	backend := &fakeSystemProxyBackend{
		current: SystemProxySnapshot{Enabled: false, Override: "orig"},
	}

	first := NewSystemProxyManagerWithBackend(backupPath, backend)
	if err := first.Sync(true, "127.0.0.1:18080"); err != nil {
		t.Fatalf("first Sync error = %v", err)
	}

	// Simulate fresh process restart with empty in-memory state but persisted backup file on disk.
	recovered := NewSystemProxyManagerWithBackend(backupPath, backend)
	if recovered.ManagedServer() != "127.0.0.1:18080" {
		t.Fatalf("expected recovered ManagedServer=127.0.0.1:18080, got %q", recovered.ManagedServer())
	}
	if err := recovered.RestoreOnExit(); err != nil {
		t.Fatalf("RestoreOnExit error = %v", err)
	}
	if backend.current.Enabled || backend.current.Override != "orig" {
		t.Fatalf("expected crash-recovered restore to original snapshot, got %+v", backend.current)
	}
}
