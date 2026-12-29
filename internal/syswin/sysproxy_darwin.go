//go:build darwin

package syswin

import (
	"errors"
	"net"
	"os/exec"
	"strings"
)

var macProxyBypassDomains = []string{
	"127.0.0.1",
	"localhost",
	"*.local",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"169.254.0.0/16",
	"100.64.0.0/10",
}

type darwinSystemProxyBackend struct{}

func newPlatformSystemProxyBackend() SystemProxyBackend {
	return &darwinSystemProxyBackend{}
}

func (b *darwinSystemProxyBackend) Read() (SystemProxySnapshot, error) {
	services := listDarwinNetworkServices()
	if len(services) == 0 {
		return SystemProxySnapshot{}, nil
	}
	svc := services[0]
	out, err := exec.Command("/usr/sbin/networksetup", "-getwebproxy", svc).Output()
	if err != nil {
		return SystemProxySnapshot{}, err
	}
	var enabled bool
	var server, port string
	for _, line := range strings.Split(string(out), "\n") {
		parts := strings.SplitN(line, ":", 2)
		if len(parts) != 2 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(parts[0]))
		val := strings.TrimSpace(parts[1])
		switch key {
		case "enabled":
			enabled = strings.EqualFold(val, "yes")
		case "server":
			server = val
		case "port":
			port = val
		}
	}
	snap := SystemProxySnapshot{Enabled: enabled}
	if server != "" && port != "" && port != "0" {
		snap.Server = net.JoinHostPort(server, port)
	}
	if bypassOut, err := exec.Command("/usr/sbin/networksetup", "-getproxybypassdomains", svc).Output(); err == nil {
		lines := make([]string, 0)
		for _, line := range strings.Split(string(bypassOut), "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" || strings.HasPrefix(trimmed, "There aren't any") {
				continue
			}
			lines = append(lines, trimmed)
		}
		snap.Override = strings.Join(lines, ";")
	}
	return snap, nil
}

func (b *darwinSystemProxyBackend) Apply(server string, _ string) error {
	host, port, err := net.SplitHostPort(normalizeProxyServer(server))
	if err != nil {
		return err
	}
	services := listDarwinNetworkServices()
	if len(services) == 0 {
		return errors.New("未检测到可用的 macOS 网络服务")
	}
	var firstErr error
	for _, svc := range services {
		for _, args := range [][]string{
			{"-setwebproxy", svc, host, port},
			{"-setsecurewebproxy", svc, host, port},
			{"-setsocksfirewallproxy", svc, host, port},
			{"-setwebproxystate", svc, "on"},
			{"-setsecurewebproxystate", svc, "on"},
			{"-setsocksfirewallproxystate", svc, "on"},
		} {
			if err := exec.Command("/usr/sbin/networksetup", args...).Run(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		bypassArgs := append([]string{"-setproxybypassdomains", svc}, macProxyBypassDomains...)
		_ = exec.Command("/usr/sbin/networksetup", bypassArgs...).Run()
	}
	return firstErr
}

func (b *darwinSystemProxyBackend) Restore(prev SystemProxySnapshot) error {
	services := listDarwinNetworkServices()
	if len(services) == 0 {
		return nil
	}
	var firstErr error
	if prev.Enabled && normalizeProxyServer(prev.Server) != "" {
		if host, port, err := net.SplitHostPort(normalizeProxyServer(prev.Server)); err == nil {
			for _, svc := range services {
				for _, args := range [][]string{
					{"-setwebproxy", svc, host, port},
					{"-setsecurewebproxy", svc, host, port},
					{"-setsocksfirewallproxy", svc, host, port},
					{"-setwebproxystate", svc, "on"},
					{"-setsecurewebproxystate", svc, "on"},
					{"-setsocksfirewallproxystate", svc, "on"},
				} {
					if err := exec.Command("/usr/sbin/networksetup", args...).Run(); err != nil && firstErr == nil {
						firstErr = err
					}
				}
			}
			return firstErr
		}
	}

	for _, svc := range services {
		for _, args := range [][]string{
			{"-setwebproxystate", svc, "off"},
			{"-setsecurewebproxystate", svc, "off"},
			{"-setsocksfirewallproxystate", svc, "off"},
		} {
			if err := exec.Command("/usr/sbin/networksetup", args...).Run(); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}

func listDarwinNetworkServices() []string {
	out, err := exec.Command("/usr/sbin/networksetup", "-listallnetworkservices").Output()
	if err != nil {
		return nil
	}
	services := make([]string, 0)
	for _, raw := range strings.Split(string(out), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "*") || strings.HasPrefix(strings.ToLower(line), "an asterisk") {
			continue
		}
		services = append(services, line)
	}
	return services
}

// CleanupServiceUserSystemProxy is a no-op on macOS where the desktop app runs in the user session.
func CleanupServiceUserSystemProxy(_ string, _ ...string) error {
	return nil
}
