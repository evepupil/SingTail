package syswin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// DefaultSystemProxyBypass lists loopback, private LAN ranges, and local hosts excluded from OS proxy forwarding.
const DefaultSystemProxyBypass = "localhost;127.*;10.*;172.16.*;172.17.*;172.18.*;172.19.*;172.20.*;172.21.*;172.22.*;172.23.*;172.24.*;172.25.*;172.26.*;172.27.*;172.28.*;172.29.*;172.30.*;172.31.*;192.168.*;169.254.*;*.local;<local>"

// SystemProxySnapshot captures the OS user-level proxy configuration so SingTail can back it up and restore it cleanly.
type SystemProxySnapshot struct {
	Enabled       bool   `json:"enabled"`
	Server        string `json:"server"`
	Override      string `json:"override"`
	AutoConfigURL string `json:"autoConfigUrl,omitempty"`
}

// SystemProxyBackend abstracts platform-specific OS proxy reading, enabling, and restoring.
type SystemProxyBackend interface {
	Read() (SystemProxySnapshot, error)
	Apply(server string, bypass string) error
	Restore(prev SystemProxySnapshot) error
}

type systemProxyBackup struct {
	ManagedServer string              `json:"managedServer"`
	Previous      SystemProxySnapshot `json:"previous"`
}

// SystemProxyManager coordinates idempotent OS system proxy takeover, original setting backup, and polite restore.
type SystemProxyManager struct {
	mu            sync.Mutex
	backupPath    string
	backend       SystemProxyBackend
	managedServer string
}

// NewSystemProxyManager creates a SystemProxyManager backed by the current platform's native OS proxy API.
func NewSystemProxyManager(backupPath string) *SystemProxyManager {
	return NewSystemProxyManagerWithBackend(backupPath, newPlatformSystemProxyBackend())
}

// NewSystemProxyManagerWithBackend creates a SystemProxyManager with a custom backend (used for unit testing).
func NewSystemProxyManagerWithBackend(backupPath string, backend SystemProxyBackend) *SystemProxyManager {
	return &SystemProxyManager{
		backupPath: strings.TrimSpace(backupPath),
		backend:    backend,
	}
}

// Sync reconciles OS system proxy state with SingTail's desired mixed-proxy takeover state.
func (m *SystemProxyManager) Sync(wantEnabled bool, server string) error {
	if m == nil || m.backend == nil {
		return nil
	}
	cleanServer := normalizeProxyServer(server)
	if !wantEnabled || cleanServer == "" {
		return m.RestoreIfManaged(cleanServer)
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	cur, err := m.backend.Read()
	if err != nil {
		return fmt.Errorf("read current system proxy: %w", err)
	}

	backup, hasBackup := m.loadBackupLocked()
	alreadyManagedTarget := cur.Enabled && equalProxyServer(cur.Server, cleanServer)
	if alreadyManagedTarget && equalProxyServer(m.managedServer, cleanServer) && hasBackup && equalProxyServer(backup.ManagedServer, cleanServer) {
		return nil
	}

	// Preserve the original pre-SingTail user proxy when switching mixed ports or recovering after restart.
	if !hasBackup {
		prev := cur
		if prev.Enabled && equalProxyServer(prev.Server, cleanServer) {
			prev = SystemProxySnapshot{
				Enabled:       false,
				Server:        "",
				Override:      cur.Override,
				AutoConfigURL: cur.AutoConfigURL,
			}
		}
		backup = systemProxyBackup{
			ManagedServer: cleanServer,
			Previous:      prev,
		}
	} else {
		backup.ManagedServer = cleanServer
	}

	if err := m.saveBackupLocked(backup); err != nil {
		return fmt.Errorf("save system proxy backup: %w", err)
	}
	if err := m.backend.Apply(cleanServer, DefaultSystemProxyBypass); err != nil {
		return fmt.Errorf("apply system proxy %s: %w", cleanServer, err)
	}
	m.managedServer = cleanServer
	return nil
}

// RestoreIfManaged restores the backed-up OS system proxy only if the OS still points to SingTail's managed address.
func (m *SystemProxyManager) RestoreIfManaged(expectedServer string) error {
	if m == nil || m.backend == nil {
		return nil
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	backup, hasBackup := m.loadBackupLocked()
	candidates := collectManagedServers(m.managedServer, backup.ManagedServer, expectedServer)
	if !hasBackup && m.managedServer == "" && len(candidates) == 0 {
		return nil
	}

	cur, err := m.backend.Read()
	if err != nil {
		return fmt.Errorf("read current system proxy: %w", err)
	}

	if cur.Enabled && matchesAnyProxyServer(cur.Server, candidates) {
		target := SystemProxySnapshot{
			Enabled:  false,
			Server:   "",
			Override: cur.Override,
		}
		if hasBackup && !(backup.Previous.Enabled && matchesAnyProxyServer(backup.Previous.Server, candidates)) {
			target = backup.Previous
		}
		if err := m.backend.Restore(target); err != nil {
			return fmt.Errorf("restore system proxy: %w", err)
		}
	}

	m.managedServer = ""
	m.removeBackupLocked()
	return nil
}

// RestoreOnExit restores any active SingTail-managed OS system proxy before application exit.
func (m *SystemProxyManager) RestoreOnExit() error {
	return m.RestoreIfManaged("")
}

// ManagedServer returns the currently tracked system proxy host:port, if any.
func (m *SystemProxyManager) ManagedServer() string {
	if m == nil {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.managedServer != "" {
		return m.managedServer
	}
	if backup, ok := m.loadBackupLocked(); ok {
		return backup.ManagedServer
	}
	return ""
}

func (m *SystemProxyManager) loadBackupLocked() (systemProxyBackup, bool) {
	if m.backupPath == "" {
		return systemProxyBackup{}, false
	}
	raw, err := os.ReadFile(m.backupPath)
	if err != nil {
		return systemProxyBackup{}, false
	}
	var b systemProxyBackup
	if err := json.Unmarshal(raw, &b); err != nil {
		return systemProxyBackup{}, false
	}
	return b, true
}

func (m *SystemProxyManager) saveBackupLocked(b systemProxyBackup) error {
	if m.backupPath == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(m.backupPath), 0o755); err != nil {
		return err
	}
	payload, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		return err
	}
	payload = append(payload, '\n')
	tmpPath := m.backupPath + ".tmp"
	if err := os.WriteFile(tmpPath, payload, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, m.backupPath); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func (m *SystemProxyManager) removeBackupLocked() {
	if m.backupPath == "" {
		return
	}
	err := os.Remove(m.backupPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = err
	}
}

func loadSystemProxyBackupFile(backupPath string) (systemProxyBackup, bool) {
	trimmed := strings.TrimSpace(backupPath)
	if trimmed == "" {
		return systemProxyBackup{}, false
	}
	raw, err := os.ReadFile(trimmed)
	if err != nil {
		return systemProxyBackup{}, false
	}
	var b systemProxyBackup
	if err := json.Unmarshal(raw, &b); err != nil {
		return systemProxyBackup{}, false
	}
	return b, true
}

func normalizeProxyServer(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimSuffix(s, "/")
	return strings.TrimSpace(s)
}

func equalProxyServer(a, b string) bool {
	na := strings.ToLower(normalizeProxyServer(a))
	nb := strings.ToLower(normalizeProxyServer(b))
	return na != "" && na == nb
}

func collectManagedServers(items ...string) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, raw := range items {
		norm := strings.ToLower(normalizeProxyServer(raw))
		if norm == "" || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out
}

func matchesAnyProxyServer(current string, candidates []string) bool {
	normCur := strings.ToLower(normalizeProxyServer(current))
	if normCur == "" {
		return false
	}
	for _, c := range candidates {
		if normCur == c {
			return true
		}
		// Match multi-scheme Windows ProxyServer strings such as "http=127.0.0.1:17899;https=127.0.0.1:17899"
		if strings.Contains(normCur, "="+c) {
			return true
		}
	}
	return false
}
