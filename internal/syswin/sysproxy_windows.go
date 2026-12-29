//go:build windows

package syswin

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	internetSettingsKeyPath = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`

	internetOptionRefresh             = 37
	internetOptionSettingsChanged     = 39
	internetOptionPerConnectionOption = 75

	internetPerConnFlags         = 1
	internetPerConnProxyServer   = 2
	internetPerConnProxyBypass   = 3
	internetPerConnAutoConfigURL = 4

	proxyTypeDirect       = 0x00000001
	proxyTypeProxy        = 0x00000002
	proxyTypeAutoProxyURL = 0x00000004
)

var (
	modWininet                  = windows.NewLazySystemDLL("wininet.dll")
	procInternetSetOptionW      = modWininet.NewProc("InternetSetOptionW")
	modWtsapi32                 = windows.NewLazySystemDLL("wtsapi32.dll")
	procWTSQueryUserToken       = modWtsapi32.NewProc("WTSQueryUserToken")
	procWTSGetActiveConsoleSess = kernel32.NewProc("WTSGetActiveConsoleSessionId")
)

// internetPerConnOptionW matches Win32 INTERNET_PER_CONN_OPTIONW on amd64 and 386.
type internetPerConnOptionW struct {
	dwOption uint32
	value    uint64
}

// internetPerConnOptionListW matches Win32 INTERNET_PER_CONN_OPTION_LISTW.
type internetPerConnOptionListW struct {
	dwSize        uint32
	pszConnection *uint16
	dwOptionCount uint32
	dwOptionError uint32
	pOptions      *internetPerConnOptionW
}

type windowsSystemProxyBackend struct{}

func newPlatformSystemProxyBackend() SystemProxyBackend {
	return &windowsSystemProxyBackend{}
}

func (b *windowsSystemProxyBackend) Read() (SystemProxySnapshot, error) {
	return readRegistryProxySnapshot(registry.CURRENT_USER, internetSettingsKeyPath)
}

func (b *windowsSystemProxyBackend) Apply(server string, bypass string) error {
	cleanServer := normalizeProxyServer(server)
	if cleanServer == "" {
		return errors.New("proxy server cannot be empty")
	}
	return setWinInetPerConnProxy(SystemProxySnapshot{
		Enabled:  true,
		Server:   cleanServer,
		Override: bypass,
	})
}

func (b *windowsSystemProxyBackend) Restore(prev SystemProxySnapshot) error {
	return setWinInetPerConnProxy(prev)
}

func setWinInetPerConnProxy(target SystemProxySnapshot) error {
	flags := uint32(proxyTypeDirect)
	if target.Enabled && normalizeProxyServer(target.Server) != "" {
		flags |= proxyTypeProxy
	}
	if strings.TrimSpace(target.AutoConfigURL) != "" {
		flags |= proxyTypeAutoProxyURL
	}

	serverPtr, err := windows.UTF16PtrFromString(normalizeProxyServer(target.Server))
	if err != nil {
		return err
	}
	bypassPtr, err := windows.UTF16PtrFromString(target.Override)
	if err != nil {
		return err
	}
	pacPtr, err := windows.UTF16PtrFromString(strings.TrimSpace(target.AutoConfigURL))
	if err != nil {
		return err
	}

	options := []internetPerConnOptionW{
		{
			dwOption: internetPerConnFlags,
			value:    uint64(flags),
		},
		{
			dwOption: internetPerConnProxyServer,
			value:    uint64(uintptr(unsafe.Pointer(serverPtr))),
		},
		{
			dwOption: internetPerConnProxyBypass,
			value:    uint64(uintptr(unsafe.Pointer(bypassPtr))),
		},
		{
			dwOption: internetPerConnAutoConfigURL,
			value:    uint64(uintptr(unsafe.Pointer(pacPtr))),
		},
	}

	list := internetPerConnOptionListW{
		dwSize:        uint32(unsafe.Sizeof(internetPerConnOptionListW{})),
		pszConnection: nil,
		dwOptionCount: uint32(len(options)),
		dwOptionError: 0,
		pOptions:      &options[0],
	}

	r1, _, callErr := procInternetSetOptionW.Call(
		0,
		internetOptionPerConnectionOption,
		uintptr(unsafe.Pointer(&list)),
		uintptr(list.dwSize),
	)
	runtime.KeepAlive(serverPtr)
	runtime.KeepAlive(bypassPtr)
	runtime.KeepAlive(pacPtr)
	runtime.KeepAlive(options)

	if r1 == 0 {
		// Fallback to direct HKCU registry write if WinINet per-connection call fails.
		if regErr := writeRegistryProxySnapshot(registry.CURRENT_USER, internetSettingsKeyPath, target); regErr != nil {
			return fmt.Errorf("InternetSetOptionW failed (%v) and registry fallback failed: %w", callErr, regErr)
		}
	}

	_, _, _ = procInternetSetOptionW.Call(0, internetOptionSettingsChanged, 0, 0)
	_, _, _ = procInternetSetOptionW.Call(0, internetOptionRefresh, 0, 0)
	return nil
}

func readRegistryProxySnapshot(root registry.Key, subkey string) (SystemProxySnapshot, error) {
	k, err := registry.OpenKey(root, subkey, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return SystemProxySnapshot{}, nil
		}
		return SystemProxySnapshot{}, err
	}
	defer func() { _ = k.Close() }()

	var snap SystemProxySnapshot
	if v, _, err := k.GetIntegerValue("ProxyEnable"); err == nil {
		snap.Enabled = v != 0
	}
	if v, _, err := k.GetStringValue("ProxyServer"); err == nil {
		snap.Server = strings.TrimSpace(v)
	}
	if v, _, err := k.GetStringValue("ProxyOverride"); err == nil {
		snap.Override = v
	}
	if v, _, err := k.GetStringValue("AutoConfigURL"); err == nil {
		snap.AutoConfigURL = strings.TrimSpace(v)
	}
	return snap, nil
}

func writeRegistryProxySnapshot(root registry.Key, subkey string, target SystemProxySnapshot) error {
	k, _, err := registry.CreateKey(root, subkey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer func() { _ = k.Close() }()

	enableVal := uint32(0)
	if target.Enabled && normalizeProxyServer(target.Server) != "" {
		enableVal = 1
	}
	if err := k.SetDWordValue("ProxyEnable", enableVal); err != nil {
		return err
	}
	if err := k.SetStringValue("ProxyServer", normalizeProxyServer(target.Server)); err != nil {
		return err
	}
	if err := k.SetStringValue("ProxyOverride", target.Override); err != nil {
		return err
	}
	if pac := strings.TrimSpace(target.AutoConfigURL); pac != "" {
		_ = k.SetStringValue("AutoConfigURL", pac)
	} else {
		_ = k.DeleteValue("AutoConfigURL")
	}
	return nil
}

// CleanupServiceUserSystemProxy is a Session-0 safety net for SingTailService (LocalSystem).
// When the service shuts down, stops sing-box, or switches back to TUN without a desktop client attached,
// it checks loaded interactive user hives in HKEY_USERS and restores any proxy still pointing at SingTail.
func CleanupServiceUserSystemProxy(backupPath string, managedServers ...string) error {
	if !IsWindowsService() {
		return nil
	}

	backup, hasBackup := loadSystemProxyBackupFile(backupPath)
	allCandidates := make([]string, 0, len(managedServers)+1)
	allCandidates = append(allCandidates, managedServers...)
	if hasBackup {
		allCandidates = append(allCandidates, backup.ManagedServer)
	}
	candidates := collectManagedServers(allCandidates...)
	if len(candidates) == 0 {
		return nil
	}

	sids := enumerateInteractiveUserSIDs()
	var firstErr error
	cleanedAny := false
	for _, sid := range sids {
		subkey := sid + `\` + internetSettingsKeyPath
		cur, err := readRegistryProxySnapshot(registry.USERS, subkey)
		if err != nil || !cur.Enabled || !matchesAnyProxyServer(cur.Server, candidates) {
			continue
		}

		target := SystemProxySnapshot{
			Enabled:  false,
			Server:   "",
			Override: cur.Override,
		}
		if hasBackup && !(backup.Previous.Enabled && matchesAnyProxyServer(backup.Previous.Server, candidates)) {
			target = backup.Previous
		}
		if err := writeRegistryProxySnapshot(registry.USERS, subkey, target); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		cleanedAny = true
	}

	if cleanedAny && strings.TrimSpace(backupPath) != "" {
		_ = os.Remove(backupPath)
	}
	return firstErr
}

func enumerateInteractiveUserSIDs() []string {
	seen := make(map[string]bool)
	sids := make([]string, 0, 4)

	if activeSID := activeConsoleUserSID(); activeSID != "" {
		seen[activeSID] = true
		sids = append(sids, activeSID)
	}

	names, err := registry.USERS.ReadSubKeyNames(-1)
	if err != nil {
		return sids
	}
	for _, name := range names {
		if !isInteractiveUserSID(name) || seen[name] {
			continue
		}
		seen[name] = true
		sids = append(sids, name)
	}
	return sids
}

func activeConsoleUserSID() string {
	sessIDRaw, _, _ := procWTSGetActiveConsoleSess.Call()
	sessID := uint32(sessIDRaw)
	if sessID == 0xFFFFFFFF {
		return ""
	}
	var token windows.Token
	r1, _, _ := procWTSQueryUserToken.Call(uintptr(sessID), uintptr(unsafe.Pointer(&token)))
	if r1 == 0 || token == 0 {
		return ""
	}
	defer func() { _ = token.Close() }()

	tu, err := token.GetTokenUser()
	if err != nil || tu == nil || tu.User.Sid == nil {
		return ""
	}
	sidStr := tu.User.Sid.String()
	if !isInteractiveUserSID(sidStr) {
		return ""
	}
	return sidStr
}

func isInteractiveUserSID(name string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	if !strings.HasPrefix(upper, "S-1-5-21-") {
		return false
	}
	if strings.HasSuffix(upper, "_CLASSES") {
		return false
	}
	return true
}
