// Package cfrelay manages built-in Cloudflare CDN relay exits (VLESS/Trojan + WS/HTTPUpgrade + TLS),
// dual-stack IPv4/IPv6 preferred endpoint optimization, and cross-platform configuration import/export.
package cfrelay

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/singtail/singtail/internal/contract"
)

const (
	// CFRelayOrgID is the reserved virtual group identifier for all built-in Cloudflare relay exits.
	CFRelayOrgID = "cf-relay"
	// CFRelayOrgName is the display name for the virtual Cloudflare relay group.
	CFRelayOrgName = "CF 中转"
	// OutboundTagPrefix prefixes sing-box outbound tags and IDs for CF relay nodes.
	OutboundTagPrefix = "cf-"

	DefaultPort        = 443
	DefaultPath        = "/"
	DefaultFingerprint = "chrome"
)

var (
	ErrNotFound = errors.New("未找到指定的 CF 中转节点")
)

// ResolvedTarget holds the effective connection target and sing-box DNS strategy for a CF relay node.
type ResolvedTarget struct {
	Server           string
	Port             int
	IsDomain         bool
	Family           string // "ipv4" | "ipv6" | "dual"
	ResolverStrategy string // "" | "ipv4_only" | "ipv6_only" | "prefer_ipv4" | "prefer_ipv6"
	StackLabel       string
	IPv6Capable      bool
}

// OutboundTag returns the canonical sing-box outbound tag for a CF relay node ID.
func OutboundTag(id string) string {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, OutboundTagPrefix) {
		return trimmed
	}
	return OutboundTagPrefix + trimmed
}

// IsCFRelayID reports whether an exit ID belongs to a built-in CF relay node.
func IsCFRelayID(id string) bool {
	return strings.HasPrefix(strings.TrimSpace(id), OutboundTagPrefix)
}

// Manager provides thread-safe CRUD and runtime status updates for CF relay nodes.
type Manager struct {
	mu    sync.RWMutex
	nodes []contract.CFRelayNode
}

// NewManager initializes a CF relay manager from persisted nodes.
func NewManager(initial []contract.CFRelayNode) *Manager {
	nodes := make([]contract.CFRelayNode, 0, len(initial))
	seen := make(map[string]bool, len(initial))
	for _, raw := range initial {
		norm, err := ValidateAndNormalize(raw)
		if err != nil {
			continue
		}
		if norm.ID == "" || seen[norm.ID] {
			norm.ID = generateNodeID()
		}
		seen[norm.ID] = true
		nodes = append(nodes, norm)
	}
	return &Manager{nodes: nodes}
}

// List returns deep copies of all configured CF relay nodes.
func (m *Manager) List() []contract.CFRelayNode {
	if m == nil {
		return []contract.CFRelayNode{}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]contract.CFRelayNode, len(m.nodes))
	for i, n := range m.nodes {
		out[i] = n.Clone()
	}
	return out
}

// Get fetches a single CF relay node by ID.
func (m *Manager) Get(id string) (contract.CFRelayNode, bool) {
	if m == nil {
		return contract.CFRelayNode{}, false
	}
	target := strings.TrimSpace(id)
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, n := range m.nodes {
		if n.ID == target {
			return n.Clone(), true
		}
	}
	return contract.CFRelayNode{}, false
}

// HasEnabled reports whether at least one enabled CF relay node exists.
func (m *Manager) HasEnabled() bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, n := range m.nodes {
		if n.Enabled {
			return true
		}
	}
	return false
}

// Upsert validates and inserts or updates a CF relay node.
func (m *Manager) Upsert(input contract.CFRelayNode) (contract.CFRelayNode, error) {
	norm, err := ValidateAndNormalize(input)
	if err != nil {
		return contract.CFRelayNode{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if norm.ID != "" {
		for i := range m.nodes {
			if m.nodes[i].ID == norm.ID {
				// Preserve runtime telemetry if omitted by edit form.
				if norm.PublicIP == "" {
					norm.PublicIP = m.nodes[i].PublicIP
				}
				if norm.Colo == "" {
					norm.Colo = m.nodes[i].Colo
				}
				if norm.LatencyMs == 0 {
					norm.LatencyMs = m.nodes[i].LatencyMs
				}
				if norm.SpeedMBps == 0 {
					norm.SpeedMBps = m.nodes[i].SpeedMBps
				}
				if norm.LastOptimizedAt == "" {
					norm.LastOptimizedAt = m.nodes[i].LastOptimizedAt
				}
				m.nodes[i] = norm.Clone()
				return norm.Clone(), nil
			}
		}
	} else {
		norm.ID = generateNodeID()
	}

	m.nodes = append(m.nodes, norm.Clone())
	return norm.Clone(), nil
}

// ImportMany validates and appends multiple imported CF relay nodes.
func (m *Manager) ImportMany(items []contract.CFRelayNode) ([]contract.CFRelayNode, error) {
	if len(items) == 0 {
		return nil, errors.New("未解析到有效的 CF 中转节点")
	}

	validated := make([]contract.CFRelayNode, 0, len(items))
	for _, item := range items {
		item.ID = ""
		if !item.Enabled {
			item.Enabled = true
		}
		norm, err := ValidateAndNormalize(item)
		if err != nil {
			return nil, err
		}
		norm.ID = generateNodeID()
		validated = append(validated, norm)
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	for _, n := range validated {
		m.nodes = append(m.nodes, n.Clone())
	}
	return validated, nil
}

// Delete removes a CF relay node by ID.
func (m *Manager) Delete(id string) error {
	target := strings.TrimSpace(id)
	if target == "" {
		return ErrNotFound
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.nodes {
		if m.nodes[i].ID == target {
			m.nodes = append(m.nodes[:i], m.nodes[i+1:]...)
			return nil
		}
	}
	return ErrNotFound
}

// UpdateNodePublicIP updates the probed egress public IP for a CF relay node.
func (m *Manager) UpdateNodePublicIP(id, publicIP string) {
	target := strings.TrimSpace(id)
	ip := strings.TrimSpace(publicIP)
	if target == "" || ip == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.nodes {
		if m.nodes[i].ID == target {
			m.nodes[i].PublicIP = ip
			return
		}
	}
}

// UpdateNodeLatency updates the measured round-trip latency for a CF relay node.
func (m *Manager) UpdateNodeLatency(id string, latencyMs int) {
	target := strings.TrimSpace(id)
	if target == "" || latencyMs <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.nodes {
		if m.nodes[i].ID == target {
			m.nodes[i].LatencyMs = latencyMs
			return
		}
	}
}

// ApplyOptimizedResult writes winning IPv4/IPv6 candidates and benchmark metrics into a node.
func (m *Manager) ApplyOptimizedResult(id string, bestV4, bestV6 *contract.CFOptimizeCandidate, sourceSummary string, now time.Time) (contract.CFRelayNode, error) {
	target := strings.TrimSpace(id)
	m.mu.Lock()
	defer m.mu.Unlock()

	for i := range m.nodes {
		if m.nodes[i].ID != target {
			continue
		}
		if bestV4 != nil && strings.TrimSpace(bestV4.Address) != "" {
			m.nodes[i].PreferredIPv4 = CleanEndpointLiteral(bestV4.Address)
		}
		if bestV6 != nil && strings.TrimSpace(bestV6.Address) != "" {
			m.nodes[i].PreferredIPv6 = CleanEndpointLiteral(bestV6.Address)
		}
		winner := pickPrimaryCandidate(m.nodes[i].PreferredStack, bestV4, bestV6)
		if winner != nil {
			if winner.LatencyMs > 0 {
				m.nodes[i].LatencyMs = winner.LatencyMs
			}
			if winner.SpeedMBps > 0 {
				m.nodes[i].SpeedMBps = winner.SpeedMBps
			}
			if winner.Colo != "" {
				m.nodes[i].Colo = winner.Colo
			}
		}
		if strings.TrimSpace(sourceSummary) != "" {
			m.nodes[i].OptimizeSource = strings.TrimSpace(sourceSummary)
		}
		m.nodes[i].LastOptimizedAt = now.Format("01-02 15:04")
		return m.nodes[i].Clone(), nil
	}
	return contract.CFRelayNode{}, ErrNotFound
}

func pickPrimaryCandidate(stack contract.CFPreferredStack, v4, v6 *contract.CFOptimizeCandidate) *contract.CFOptimizeCandidate {
	if stack == contract.CFStackIPv6 && v6 != nil {
		return v6
	}
	if v4 != nil {
		return v4
	}
	return v6
}

// ListExitNodes projects all CF relay nodes into unified contract.ExitNode items.
func (m *Manager) ListExitNodes(globalTransport contract.ExitTransportMode) []contract.ExitNode {
	if m == nil {
		return []contract.ExitNode{}
	}
	nodes := m.List()
	out := make([]contract.ExitNode, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, ToExitNode(n, globalTransport))
	}
	return out
}

// ToExitNode converts one CFRelayNode into a first-class ExitNode for dashboard display and routing.
func ToExitNode(n contract.CFRelayNode, globalTransport contract.ExitTransportMode) contract.ExitNode {
	resolved := ResolveTargetAddress(n, globalTransport)
	region := "Cloudflare"
	if colo := strings.TrimSpace(n.Colo); colo != "" {
		if label := ColoDisplayName(colo); label != "" {
			region = label
		} else {
			region = colo
		}
	}

	endpointDisplay := resolved.Server
	if resolved.Port != DefaultPort && resolved.Port > 0 {
		endpointDisplay = net.JoinHostPort(resolved.Server, strconv.Itoa(resolved.Port))
	}

	pubIP := strings.TrimSpace(n.PublicIP)
	if pubIP == "" {
		pubIP = "-"
	}

	return contract.ExitNode{
		ID:          n.ID,
		Source:      contract.ExitSourceCFRelay,
		CFRelayID:   n.ID,
		OrgID:       CFRelayOrgID,
		OrgName:     CFRelayOrgName,
		Hostname:    n.ServerName,
		Label:       n.Name,
		TailscaleIP: "",
		Endpoint:    endpointDisplay,
		PublicIP:    pubIP,
		Region:      region,
		RelayMode:   resolved.StackLabel,
		LatencyMs:   n.LatencyMs,
		SpeedMBps:   n.SpeedMBps,
		Online:      n.Enabled,
		Healthy:     n.Enabled,
		IPv6Capable: resolved.IPv6Capable,
	}
}

// ValidateAndNormalize checks all fields of a CFRelayNode and populates safe defaults.
func ValidateAndNormalize(in contract.CFRelayNode) (contract.CFRelayNode, error) {
	out := in.Clone()
	out.ID = strings.TrimSpace(out.ID)
	if out.ID != "" && !strings.HasPrefix(out.ID, OutboundTagPrefix) {
		out.ID = OutboundTagPrefix + out.ID
	}

	out.Protocol = contract.CFProtocol(strings.ToLower(strings.TrimSpace(string(out.Protocol))))
	if out.Protocol == "" {
		out.Protocol = contract.CFProtocolVLESS
	}
	switch out.Protocol {
	case contract.CFProtocolVLESS, contract.CFProtocolTrojan:
	default:
		return contract.CFRelayNode{}, fmt.Errorf("不支持的 CF 中转协议 %q（仅支持 vless / trojan）", out.Protocol)
	}

	out.Transport = contract.CFTransport(strings.ToLower(strings.TrimSpace(string(out.Transport))))
	if out.Transport == "" {
		out.Transport = contract.CFTransportWS
	}
	switch out.Transport {
	case contract.CFTransportWS, contract.CFTransportHTTPUpgrade:
	default:
		return contract.CFRelayNode{}, fmt.Errorf("不支持的传输方式 %q（仅支持 ws / httpupgrade）", out.Transport)
	}

	out.ServerName = cleanHostname(out.ServerName)
	out.Host = cleanHostname(out.Host)
	if out.ServerName == "" && out.Host != "" {
		out.ServerName = out.Host
	}
	if out.Host == "" && out.ServerName != "" {
		out.Host = out.ServerName
	}
	if out.ServerName == "" {
		return contract.CFRelayNode{}, errors.New("CF 中转域名（SNI）不能为空")
	}

	if out.Port == 0 {
		out.Port = DefaultPort
	}
	if out.Port < 1 || out.Port > 65535 {
		return contract.CFRelayNode{}, fmt.Errorf("端口须在 1～65535 之间（当前为 %d）", out.Port)
	}

	out.Path = strings.TrimSpace(out.Path)
	if out.Path == "" {
		out.Path = DefaultPath
	} else if !strings.HasPrefix(out.Path, "/") {
		out.Path = "/" + out.Path
	}

	out.UUID = strings.TrimSpace(out.UUID)
	out.Password = strings.TrimSpace(out.Password)
	switch out.Protocol {
	case contract.CFProtocolVLESS:
		if out.UUID == "" {
			return contract.CFRelayNode{}, errors.New("VLESS 协议必须填写 UUID")
		}
		out.Password = ""
	case contract.CFProtocolTrojan:
		if out.Password == "" {
			return contract.CFRelayNode{}, errors.New("Trojan 协议必须填写密码")
		}
		out.UUID = ""
	}

	out.Fingerprint = strings.ToLower(strings.TrimSpace(out.Fingerprint))
	if out.Fingerprint == "" {
		out.Fingerprint = DefaultFingerprint
	}
	switch out.Fingerprint {
	case "chrome", "firefox", "safari", "edge", "ios", "android", "qq", "360", "random", "randomized", "none":
	default:
		return contract.CFRelayNode{}, fmt.Errorf("不支持的 TLS 指纹 %q", out.Fingerprint)
	}

	if len(out.ALPN) > 0 {
		cleanALPN := make([]string, 0, len(out.ALPN))
		for _, a := range out.ALPN {
			if trimmed := strings.TrimSpace(a); trimmed != "" {
				cleanALPN = append(cleanALPN, trimmed)
			}
		}
		out.ALPN = cleanALPN
	}

	out.PreferredIPv4 = CleanEndpointLiteral(out.PreferredIPv4)
	if out.PreferredIPv4 != "" {
		if err := validateEndpointValue(out.PreferredIPv4, "ipv4"); err != nil {
			return contract.CFRelayNode{}, err
		}
	}

	out.PreferredIPv6 = CleanEndpointLiteral(out.PreferredIPv6)
	if out.PreferredIPv6 != "" {
		if err := validateEndpointValue(out.PreferredIPv6, "ipv6"); err != nil {
			return contract.CFRelayNode{}, err
		}
	}

	out.PreferredStack = contract.CFPreferredStack(strings.ToLower(strings.TrimSpace(string(out.PreferredStack))))
	if out.PreferredStack == "" {
		out.PreferredStack = contract.CFStackAuto
	}
	switch out.PreferredStack {
	case contract.CFStackAuto, contract.CFStackIPv4, contract.CFStackIPv6:
	default:
		return contract.CFRelayNode{}, fmt.Errorf("不支持的协议栈偏好 %q（仅支持 auto / ipv4 / ipv6）", out.PreferredStack)
	}

	out.Name = strings.TrimSpace(out.Name)
	if out.Name == "" {
		out.Name = out.ServerName
	}

	return out, nil
}

// ResolveTargetAddress chooses the active connection endpoint, DNS resolution strategy,
// and display badge according to both global ExitTransport and node dual-stack settings.
func ResolveTargetAddress(n contract.CFRelayNode, globalTransport contract.ExitTransportMode) ResolvedTarget {
	port := n.Port
	if port <= 0 || port > 65535 {
		port = DefaultPort
	}

	v4Val, v4Kind := ClassifyEndpoint(n.PreferredIPv4)
	v6Val, v6Kind := ClassifyEndpoint(n.PreferredIPv6)

	hasV4 := v4Val != ""
	hasV6 := v6Val != ""
	// CF SNI domain and preferred domains naturally carry dual-stack AAAA records on Cloudflare.
	ipv6Capable := hasV6 || v4Kind == "domain" || !hasV4

	effective := string(contract.CFStackAuto)
	switch globalTransport {
	case contract.TransportIPv6:
		effective = "ipv6"
	case contract.TransportIPv4:
		effective = "ipv4"
	default:
		if n.PreferredStack == contract.CFStackIPv6 {
			effective = "ipv6"
		} else if n.PreferredStack == contract.CFStackIPv4 {
			effective = "ipv4"
		}
	}

	switch effective {
	case "ipv6":
		if hasV6 {
			label := "CF · IPv6 优选"
			strategy := ""
			if v6Kind == "domain" {
				label = "CF · IPv6 域名"
				strategy = "ipv6_only"
			}
			return ResolvedTarget{
				Server:           v6Val,
				Port:             port,
				IsDomain:         v6Kind == "domain",
				Family:           "ipv6",
				ResolverStrategy: strategy,
				StackLabel:       label,
				IPv6Capable:      true,
			}
		}
		if v4Kind == "domain" {
			return ResolvedTarget{
				Server:           v4Val,
				Port:             port,
				IsDomain:         true,
				Family:           "ipv6",
				ResolverStrategy: "ipv6_only",
				StackLabel:       "CF · IPv6 优选域名",
				IPv6Capable:      true,
			}
		}
		return ResolvedTarget{
			Server:           n.ServerName,
			Port:             port,
			IsDomain:         true,
			Family:           "ipv6",
			ResolverStrategy: "ipv6_only",
			StackLabel:       "CF · IPv6 域名",
			IPv6Capable:      ipv6Capable,
		}

	case "ipv4":
		if hasV4 && v4Kind != "ipv6" {
			label := "CF · IPv4 优选"
			strategy := ""
			if v4Kind == "domain" {
				label = "CF · IPv4 优选域名"
				strategy = "ipv4_only"
			}
			return ResolvedTarget{
				Server:           v4Val,
				Port:             port,
				IsDomain:         v4Kind == "domain",
				Family:           "ipv4",
				ResolverStrategy: strategy,
				StackLabel:       label,
				IPv6Capable:      ipv6Capable,
			}
		}
		if v6Kind == "domain" {
			return ResolvedTarget{
				Server:           v6Val,
				Port:             port,
				IsDomain:         true,
				Family:           "ipv4",
				ResolverStrategy: "ipv4_only",
				StackLabel:       "CF · IPv4 优选域名",
				IPv6Capable:      ipv6Capable,
			}
		}
		return ResolvedTarget{
			Server:           n.ServerName,
			Port:             port,
			IsDomain:         true,
			Family:           "ipv4",
			ResolverStrategy: "ipv4_only",
			StackLabel:       "CF · IPv4 域名",
			IPv6Capable:      ipv6Capable,
		}

	default: // auto / dual-stack
		if hasV4 && hasV6 {
			strategy := ""
			if v4Kind == "domain" {
				strategy = "prefer_ipv4"
			}
			return ResolvedTarget{
				Server:           v4Val,
				Port:             port,
				IsDomain:         v4Kind == "domain",
				Family:           "dual",
				ResolverStrategy: strategy,
				StackLabel:       "CF · 双栈优选",
				IPv6Capable:      true,
			}
		}
		if hasV4 {
			label := "CF · IPv4 优选"
			if v4Kind == "domain" {
				label = "CF · 优选域名"
			}
			return ResolvedTarget{
				Server:           v4Val,
				Port:             port,
				IsDomain:         v4Kind == "domain",
				Family:           v4Kind,
				ResolverStrategy: "",
				StackLabel:       label,
				IPv6Capable:      ipv6Capable,
			}
		}
		if hasV6 {
			label := "CF · IPv6 优选"
			strategy := ""
			if v6Kind == "domain" {
				label = "CF · 优选域名"
				strategy = "prefer_ipv6"
			}
			return ResolvedTarget{
				Server:           v6Val,
				Port:             port,
				IsDomain:         v6Kind == "domain",
				Family:           v6Kind,
				ResolverStrategy: strategy,
				StackLabel:       label,
				IPv6Capable:      true,
			}
		}
		return ResolvedTarget{
			Server:           n.ServerName,
			Port:             port,
			IsDomain:         true,
			Family:           "dual",
			ResolverStrategy: "",
			StackLabel:       "CF · 域名直连",
			IPv6Capable:      true,
		}
	}
}

// SplitWSEarlyData splits optional ?ed=<bytes> query parameter from a WebSocket path
// into sing-box's native max_early_data setting while preserving other query parameters.
func SplitWSEarlyData(rawPath string) (cleanPath string, maxEarlyData int) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return DefaultPath, 0
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = "/" + trimmed
	}
	qIdx := strings.IndexByte(trimmed, '?')
	if qIdx < 0 {
		return trimmed, 0
	}
	base := trimmed[:qIdx]
	queryRaw := trimmed[qIdx+1:]
	vals, err := url.ParseQuery(queryRaw)
	if err != nil {
		return trimmed, 0
	}
	edStr := strings.TrimSpace(vals.Get("ed"))
	if edStr == "" {
		return trimmed, 0
	}
	edVal, convErr := strconv.Atoi(edStr)
	if convErr != nil || edVal <= 0 {
		return trimmed, 0
	}
	vals.Del("ed")
	if base == "" {
		base = "/"
	}
	if len(vals) == 0 {
		return base, edVal
	}
	return base + "?" + vals.Encode(), edVal
}

// ClassifyEndpoint returns the cleaned endpoint string and its kind: "", "ipv4", "ipv6", or "domain".
func ClassifyEndpoint(raw string) (string, string) {
	cleaned := CleanEndpointLiteral(raw)
	if cleaned == "" {
		return "", ""
	}
	if ip := net.ParseIP(cleaned); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			return v4.String(), "ipv4"
		}
		return ip.String(), "ipv6"
	}
	return strings.ToLower(cleaned), "domain"
}

// CleanEndpointLiteral trims whitespace, URL scheme prefixes, and surrounding IPv6 brackets.
func CleanEndpointLiteral(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if idx := strings.Index(s, "://"); idx >= 0 {
		if parsed, err := url.Parse(s); err == nil && parsed.Hostname() != "" {
			s = parsed.Hostname()
		}
	}
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		s = strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	}
	if ip := net.ParseIP(s); ip != nil {
		if v4 := ip.To4(); v4 != nil {
			return v4.String()
		}
		return ip.String()
	}
	// Strip accidental trailing :port for IPv4 or domain if not an IPv6 literal.
	if strings.Count(s, ":") == 1 {
		if host, _, err := net.SplitHostPort(s); err == nil && host != "" {
			s = host
		}
	}
	s = strings.TrimSuffix(strings.TrimSpace(s), "/")
	return s
}

func cleanHostname(raw string) string {
	s := CleanEndpointLiteral(raw)
	if s == "" {
		return ""
	}
	return strings.ToLower(s)
}

func validateEndpointValue(val, expectedFamily string) error {
	if strings.ContainsAny(val, " \t\r\n/") {
		return fmt.Errorf("优选地址 %q 格式无效，不能包含空格或路径", val)
	}
	if ip := net.ParseIP(val); ip != nil {
		isV4 := ip.To4() != nil
		if expectedFamily == "ipv4" && !isV4 {
			return fmt.Errorf("IPv4 优选地址不能填写 IPv6 地址 %q，请填到 IPv6 优选栏", val)
		}
		if expectedFamily == "ipv6" && isV4 {
			return fmt.Errorf("IPv6 优选地址不能填写 IPv4 地址 %q，请填到 IPv4 优选栏", val)
		}
		return nil
	}
	if !isLikelyDomain(val) {
		return fmt.Errorf("优选地址 %q 既不是合法 IP 也不是有效域名", val)
	}
	return nil
}

func isLikelyDomain(s string) bool {
	if len(s) < 3 || len(s) > 253 || !strings.Contains(s, ".") {
		return false
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '.' {
			continue
		}
		return false
	}
	return !strings.HasPrefix(s, ".") && !strings.HasSuffix(s, ".")
}

func generateNodeID() string {
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return OutboundTagPrefix + hex.EncodeToString(buf[:])
	}
	return fmt.Sprintf("%s%d", OutboundTagPrefix, time.Now().UnixNano())
}
