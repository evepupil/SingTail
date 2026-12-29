//go:build !windows && !darwin

package syswin

type stubSystemProxyBackend struct{}

func newPlatformSystemProxyBackend() SystemProxyBackend {
	return &stubSystemProxyBackend{}
}

func (b *stubSystemProxyBackend) Read() (SystemProxySnapshot, error) {
	return SystemProxySnapshot{}, nil
}

func (b *stubSystemProxyBackend) Apply(_ string, _ string) error {
	return nil
}

func (b *stubSystemProxyBackend) Restore(_ SystemProxySnapshot) error {
	return nil
}

// CleanupServiceUserSystemProxy is a no-op on non-Windows platforms.
func CleanupServiceUserSystemProxy(_ string, _ ...string) error {
	return nil
}
