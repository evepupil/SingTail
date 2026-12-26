package engine

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/singtail/singtail/internal/contract"
)

const (
	// WindowsTransportFirewallRuleName is the managed Windows Firewall rule name for Tailscale UDP family filtering.
	WindowsTransportFirewallRuleName = "SingTail-Endpoint-Transport"
	// DarwinTransportPFAnchor is the isolated macOS pf anchor used for Tailscale UDP family filtering.
	DarwinTransportPFAnchor = "com.apple/singtail.transport"

	maxEndpointPortScanSpan = uint16(200)
	guardCommandTimeout     = 6 * time.Second

	windowsIPv4BlockRanges = "1.0.0.0-126.255.255.255,128.0.0.0-255.255.255.255"
	windowsIPv6BlockRanges = "2000::/3,fc00::/7,fe80::/10"
)

// TransportGuard enforces single-stack (IPv6-only or IPv4-only) UDP transport on managed Tailscale listen ports
// so magicsock cannot fall back to a lossy address family during congestion.
type TransportGuard interface {
	Apply(ctx context.Context, binPath string, mode contract.ExitTransportMode, ports []uint16) error
	Clear(ctx context.Context) error
}

type transportGuardWarningChecker interface {
	CheckWarning(ctx context.Context, mode contract.ExitTransportMode) string
}

// CommandExecFunc runs a system command with optional stdin and returns combined output.
type CommandExecFunc func(ctx context.Context, stdin string, name string, args ...string) ([]byte, error)

type systemTransportGuard struct {
	targetGOOS string
	execFn     CommandExecFunc
}

// NewSystemTransportGuard creates a platform-aware TransportGuard for the current OS.
func NewSystemTransportGuard() TransportGuard {
	return &systemTransportGuard{
		targetGOOS: runtime.GOOS,
		execFn:     defaultGuardExec,
	}
}

func newTransportGuardForTest(targetGOOS string, execFn CommandExecFunc) TransportGuard {
	return &systemTransportGuard{
		targetGOOS: targetGOOS,
		execFn:     execFn,
	}
}

func defaultGuardExec(ctx context.Context, stdin string, name string, args ...string) ([]byte, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmdCtx, cancel := context.WithTimeout(ctx, guardCommandTimeout)
	defer cancel()

	cmd := newCoreCommand(cmdCtx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	return out.Bytes(), err
}

func (g *systemTransportGuard) Apply(ctx context.Context, binPath string, mode contract.ExitTransportMode, ports []uint16) error {
	if g == nil || g.execFn == nil {
		return nil
	}
	cleanPorts := normalizePortList(ports)
	if mode != contract.TransportIPv6 && mode != contract.TransportIPv4 || len(cleanPorts) == 0 {
		return g.Clear(ctx)
	}

	switch g.targetGOOS {
	case "windows":
		// Always delete any stale rule first (ignore failure when rule does not exist yet).
		delArgs := buildWindowsFirewallDeleteArgs()
		_, _ = g.execFn(ctx, "", "netsh", delArgs...)

		for _, addArgs := range buildWindowsFirewallAddArgs(binPath, mode, cleanPorts) {
			out, err := g.execFn(ctx, "", "netsh", addArgs...)
			if err != nil {
				_, _ = g.execFn(ctx, "", "netsh", delArgs...)
				detail := strings.TrimSpace(string(out))
				if detail == "" {
					detail = err.Error()
				}
				return fmt.Errorf("应用出口传输协议过滤规则失败: %s", detail)
			}
		}
		return nil

	case "darwin":
		rulesText := buildDarwinPFRules(mode, cleanPorts)
		if rulesText == "" {
			return g.Clear(ctx)
		}
		out, err := g.execFn(ctx, rulesText, "pfctl", "-a", DarwinTransportPFAnchor, "-f", "-")
		if err != nil {
			detail := strings.TrimSpace(string(out))
			if detail == "" {
				detail = err.Error()
			}
			return fmt.Errorf("应用 macOS 出口传输协议过滤规则失败: %s", detail)
		}
		return nil

	default:
		return nil
	}
}

func (g *systemTransportGuard) Clear(ctx context.Context) error {
	if g == nil || g.execFn == nil {
		return nil
	}
	switch g.targetGOOS {
	case "windows":
		_, _ = g.execFn(ctx, "", "netsh", buildWindowsFirewallDeleteArgs()...)
	case "darwin":
		_, _ = g.execFn(ctx, "", "pfctl", "-a", DarwinTransportPFAnchor, "-F", "rules")
	}
	return nil
}

// CheckWarning inspects whether the OS firewall is active for single-stack Windows transport enforcement
// and returns a user-facing warning string when the rule cannot take effect.
func (g *systemTransportGuard) CheckWarning(ctx context.Context, mode contract.ExitTransportMode) string {
	if g == nil || g.execFn == nil || g.targetGOOS != "windows" {
		return ""
	}
	if mode != contract.TransportIPv6 && mode != contract.TransportIPv4 {
		return ""
	}
	out, err := g.execFn(ctx, "", "netsh", "advfirewall", "show", "currentprofile", "state")
	if err != nil {
		return ""
	}
	offProfiles := parseWindowsDisabledFirewallProfiles(string(out))
	if len(offProfiles) == 0 {
		return ""
	}
	return formatWindowsFirewallWarning(mode, offProfiles)
}

func parseWindowsDisabledFirewallProfiles(output string) []string {
	var off []string
	seen := make(map[string]bool, 3)
	currentProfile := ""

	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		lower := strings.ToLower(line)
		switch {
		case strings.Contains(lower, "domain profile") || strings.Contains(line, "域配置文件"):
			currentProfile = "域"
			continue
		case strings.Contains(lower, "private profile") || strings.Contains(line, "专用配置文件"):
			currentProfile = "专用"
			continue
		case strings.Contains(lower, "public profile") || strings.Contains(line, "公用配置文件"):
			currentProfile = "公用"
			continue
		}
		if currentProfile == "" {
			continue
		}
		if strings.HasPrefix(lower, "state") || strings.HasPrefix(line, "状态") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				val := strings.ToLower(fields[len(fields)-1])
				if val == "off" || val == "关闭" {
					if !seen[currentProfile] {
						seen[currentProfile] = true
						off = append(off, currentProfile)
					}
				}
			}
			currentProfile = ""
		}
	}
	return off
}

func formatWindowsFirewallWarning(mode contract.ExitTransportMode, offProfiles []string) string {
	modeLabel := "「仅 IPv6 传输」"
	fallbackLabel := "IPv4"
	if mode == contract.TransportIPv4 {
		modeLabel = "「仅 IPv4 传输」"
		fallbackLabel = "IPv6"
	}
	return fmt.Sprintf(
		"检测到 Windows 防火墙当前处于关闭状态（%s），%s拦截规则不会生效，Tailscale 仍可能回退到 %s",
		strings.Join(offProfiles, "、"),
		modeLabel,
		fallbackLabel,
	)
}

func buildWindowsFirewallDeleteArgs() []string {
	return []string{
		"advfirewall", "firewall", "delete", "rule",
		"name=" + WindowsTransportFirewallRuleName,
	}
}

func buildWindowsFirewallAddArgs(binPath string, mode contract.ExitTransportMode, ports []uint16) [][]string {
	remoteIP := windowsIPv4BlockRanges
	if mode == contract.TransportIPv4 {
		remoteIP = windowsIPv6BlockRanges
	}
	portCSV := joinPortsCSV(ports)
	cleanProgram := filepath.Clean(strings.TrimSpace(binPath))

	buildDir := func(dir string) []string {
		args := []string{
			"advfirewall", "firewall", "add", "rule",
			"name=" + WindowsTransportFirewallRuleName,
			"dir=" + dir,
			"action=block",
			"protocol=UDP",
			"localport=" + portCSV,
			"remoteip=" + remoteIP,
			"profile=any",
		}
		if cleanProgram != "" && cleanProgram != "." {
			args = append(args, "program="+cleanProgram)
		}
		return args
	}

	return [][]string{
		buildDir("out"),
		buildDir("in"),
	}
}

func buildDarwinPFRules(mode contract.ExitTransportMode, ports []uint16) string {
	cleanPorts := normalizePortList(ports)
	if len(cleanPorts) == 0 {
		return ""
	}
	portExpr := strconv.Itoa(int(cleanPorts[0]))
	if len(cleanPorts) > 1 {
		parts := make([]string, len(cleanPorts))
		for i, p := range cleanPorts {
			parts[i] = strconv.Itoa(int(p))
		}
		portExpr = "{ " + strings.Join(parts, ", ") + " }"
	}

	switch mode {
	case contract.TransportIPv6:
		return fmt.Sprintf(
			"block drop out quick inet proto udp from any port %s to ! 127.0.0.0/8\nblock drop in quick inet proto udp from ! 127.0.0.0/8 to any port %s\n",
			portExpr, portExpr,
		)
	case contract.TransportIPv4:
		return fmt.Sprintf(
			"block drop out quick inet6 proto udp from any port %s to ! ::1\nblock drop in quick inet6 proto udp from ! ::1 to any port %s\n",
			portExpr, portExpr,
		)
	default:
		return ""
	}
}

func normalizePortList(ports []uint16) []uint16 {
	if len(ports) == 0 {
		return nil
	}
	out := make([]uint16, 0, len(ports))
	seen := make(map[uint16]bool, len(ports))
	for _, p := range ports {
		if p == 0 || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	slices.Sort(out)
	return out
}

func joinPortsCSV(ports []uint16) string {
	parts := make([]string, len(ports))
	for i, p := range ports {
		parts[i] = strconv.Itoa(int(p))
	}
	return strings.Join(parts, ",")
}

// AllocateEndpointListenPorts selects deterministic, currently free dual-stack UDP ports
// starting at DefaultTailscaleBasePort (41641) for every organization with online exit nodes.
func AllocateEndpointListenPorts(orgs []contract.Organization, nodes []contract.ExitNode) (map[string]uint16, []uint16) {
	activeOrgs := orderedActiveOrgIDs(orgs, nodes)
	if len(activeOrgs) == 0 {
		return nil, nil
	}

	portByOrg := make(map[string]uint16, len(activeOrgs))
	allocated := make([]uint16, 0, len(activeOrgs))
	candidate := DefaultTailscaleBasePort
	maxPort := DefaultTailscaleBasePort + maxEndpointPortScanSpan

	for _, orgID := range activeOrgs {
		chosen := uint16(0)
		for candidate <= maxPort {
			p := candidate
			candidate++
			if isDualStackUDPPortAvailable(p) {
				chosen = p
				break
			}
		}
		if chosen == 0 {
			chosen = candidate
			candidate++
		}
		portByOrg[orgID] = chosen
		allocated = append(allocated, chosen)
	}
	return portByOrg, allocated
}

func orderedActiveOrgIDs(orgs []contract.Organization, nodes []contract.ExitNode) []string {
	orgOrder := make([]string, 0, len(orgs))
	seenOrg := make(map[string]bool, len(orgs))
	for _, org := range orgs {
		if org.ID != "" && !seenOrg[org.ID] {
			seenOrg[org.ID] = true
			orgOrder = append(orgOrder, org.ID)
		}
	}
	hasNode := make(map[string]bool, len(orgOrder))
	for _, n := range nodes {
		if !n.Online || strings.TrimSpace(n.TailscaleIP) == "" {
			continue
		}
		if n.OrgID != "" && !seenOrg[n.OrgID] {
			seenOrg[n.OrgID] = true
			orgOrder = append(orgOrder, n.OrgID)
		}
		hasNode[n.OrgID] = true
	}

	out := make([]string, 0, len(orgOrder))
	for _, id := range orgOrder {
		if hasNode[id] {
			out = append(out, id)
		}
	}
	return out
}

func isDualStackUDPPortAvailable(port uint16) bool {
	if port == 0 {
		return false
	}
	addr := net.JoinHostPort("", strconv.Itoa(int(port)))
	c4, err := net.ListenPacket("udp4", addr)
	if err != nil {
		return false
	}
	_ = c4.Close()

	c6, err := net.ListenPacket("udp6", addr)
	if err != nil {
		// If the host OS completely lacks IPv6 support, treat udp4 availability as sufficient;
		// otherwise (address already in use on udp6), skip this port.
		msg := strings.ToLower(err.Error())
		if strings.Contains(msg, "address already in use") || strings.Contains(msg, "only one usage of each socket address") {
			return false
		}
		return true
	}
	_ = c6.Close()
	return true
}
