package engine

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/singtail/singtail/internal/contract"
)

const (
	// MinTunMTU is the minimum supported TUN MTU value.
	MinTunMTU = 1280
	// MaxTunMTU is the maximum supported TUN MTU value.
	MaxTunMTU = 1500
	// DefaultTunMTU is the default TUN MTU balancing direct throughput and nested-router compatibility.
	DefaultTunMTU = 1400

	// MinSniffTimeoutMs is the minimum sniff timeout (0 disables sniffing).
	MinSniffTimeoutMs = 0
	// MaxSniffTimeoutMs is the maximum configurable sniff timeout.
	MaxSniffTimeoutMs = 2000
	// DefaultSniffTimeoutMs is the default sniff timeout optimized for weak networks.
	DefaultSniffTimeoutMs = 150

	// MinMixedPort is the minimum configurable local mixed proxy port.
	MinMixedPort = 1024
	// MaxMixedPort is the maximum configurable local mixed proxy port.
	MaxMixedPort = 65535

	reservedDaemonPort   = 4189
	reservedClashAPIPort = 19090

	dnsBootstrapTag       = "dns-bootstrap"
	defaultCnDoHIPv4      = "https://223.5.5.5/dns-query"
	defaultCnDoHIPv6      = "https://[2400:3200::1]/dns-query"
	defaultBootstrapDNSIP = "223.5.5.5"
	defaultBootstrapIPv6  = "2400:3200::1"
)

var (
	defaultPrivateExcludeCIDRs = []string{
		"192.168.0.0/16",
		"10.0.0.0/8",
		"172.16.0.0/12",
		"169.254.0.0/16",
		"224.0.0.0/4",
	}

	videoP2PUDPPorts = []int{3478, 20071}

	videoPCDNDomainSuffixes = []string{
		"mcdn.bilivideo.cn",
		"mcdn.bilivideo.com",
		"szbdyd.com",
		"xycdn.com",
		"onethingpcs.com",
		"kuiniuca.com",
		"uhabo.com",
		"saxysec.com",
		"pcdn.biliapi.net",
		"pcdn.xmcdn.com",
		"p2p.huya.com",
	}
)

// MixedProxyAddr returns the local host:port string for the configured mixed inbound port.
func MixedProxyAddr(port int) string {
	if port < MinMixedPort || port > MaxMixedPort {
		port = DefaultMixedPort
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}

// ValidateAndNormalizeSettings validates user network tuning settings and fills defaults for omitted values.
func ValidateAndNormalizeSettings(in contract.SystemSettings) (contract.SystemSettings, error) {
	defaults := contract.DefaultSystemSettings()
	out := in.Clone()

	if out.AutoUpdateRulesDays < 0 {
		return contract.SystemSettings{}, errors.New("规则更新周期不能为负数")
	}

	out.ProxyMode = contract.ProxyMode(strings.ToLower(strings.TrimSpace(string(out.ProxyMode))))
	if out.ProxyMode == "" {
		out.ProxyMode = defaults.ProxyMode
	}
	switch out.ProxyMode {
	case contract.ProxyModeTun, contract.ProxyModeMixed:
	default:
		return contract.SystemSettings{}, fmt.Errorf("不支持的接入模式 %q（仅支持 tun / mixed）", out.ProxyMode)
	}

	if out.MixedPort == 0 {
		out.MixedPort = defaults.MixedPort
	}
	if out.MixedPort < MinMixedPort || out.MixedPort > MaxMixedPort {
		return contract.SystemSettings{}, fmt.Errorf("本地混合端口须在 %d～%d 之间", MinMixedPort, MaxMixedPort)
	}
	if out.MixedPort == reservedDaemonPort || out.MixedPort == reservedClashAPIPort {
		return contract.SystemSettings{}, fmt.Errorf("本地混合端口 %d 与内置控制端口冲突，请更换其他端口", out.MixedPort)
	}

	out.ExitTransport = contract.ExitTransportMode(strings.ToLower(strings.TrimSpace(string(out.ExitTransport))))
	if out.ExitTransport == "" {
		out.ExitTransport = defaults.ExitTransport
	}
	switch out.ExitTransport {
	case contract.TransportAuto, contract.TransportIPv6, contract.TransportIPv4:
	default:
		return contract.SystemSettings{}, fmt.Errorf("不支持的出口传输协议 %q（仅支持 auto / ipv6 / ipv4）", out.ExitTransport)
	}

	if out.TunMTU == 0 {
		out.TunMTU = defaults.TunMTU
	}
	if out.TunMTU < MinTunMTU || out.TunMTU > MaxTunMTU {
		return contract.SystemSettings{}, fmt.Errorf("虚拟网卡 MTU 须在 %d～%d 之间", MinTunMTU, MaxTunMTU)
	}

	out.TunStack = strings.ToLower(strings.TrimSpace(out.TunStack))
	if out.TunStack == "" {
		out.TunStack = defaults.TunStack
	}
	switch out.TunStack {
	case "mixed", "system", "gvisor":
	default:
		return contract.SystemSettings{}, fmt.Errorf("不支持的虚拟网卡协议栈 %q（仅支持 mixed / system / gvisor）", out.TunStack)
	}

	normalizedCIDRs, err := normalizeCIDRList(out.TunExcludeCIDRs)
	if err != nil {
		return contract.SystemSettings{}, err
	}
	out.TunExcludeCIDRs = normalizedCIDRs

	if out.SniffTimeoutMs < MinSniffTimeoutMs || out.SniffTimeoutMs > MaxSniffTimeoutMs {
		return contract.SystemSettings{}, fmt.Errorf("协议嗅探超时须在 %d～%d 毫秒之间", MinSniffTimeoutMs, MaxSniffTimeoutMs)
	}

	out.CnDNSServer = strings.TrimSpace(out.CnDNSServer)
	if out.CnDNSServer == "" {
		out.CnDNSServer = defaults.CnDNSServer
	}
	if _, _, err := parseDNSServerSpec(out.CnDNSServer, dnsCNTag, "", dnsBootstrapTag); err != nil {
		return contract.SystemSettings{}, fmt.Errorf("国内域名解析地址无效: %w", err)
	}

	out.ProxyDNSServer = strings.TrimSpace(out.ProxyDNSServer)
	if out.ProxyDNSServer == "" {
		out.ProxyDNSServer = defaults.ProxyDNSServer
	}
	if _, _, err := parseDNSServerSpec(out.ProxyDNSServer, dnsProxyTag, defaultExitTag, dnsCNTag); err != nil {
		return contract.SystemSettings{}, fmt.Errorf("海外域名解析地址无效: %w", err)
	}

	out.FallbackProxyAddr = strings.TrimSpace(out.FallbackProxyAddr)
	if out.FallbackProxyEnabled {
		fb, err := buildFallbackProxyOutbound(out.FallbackProxyAddr)
		if err != nil {
			return contract.SystemSettings{}, err
		}
		if fbHost, _ := fb["server"].(string); isLoopbackHost(fbHost) {
			if fbPort, _ := fb["server_port"].(int); fbPort == out.MixedPort {
				return contract.SystemSettings{}, fmt.Errorf("本地代理转发端口 %d 不能与本地混合端口相同，避免环路", out.MixedPort)
			}
		}
	}

	return out, nil
}

func isLoopbackHost(host string) bool {
	trimmed := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	if trimmed == "" || trimmed == "localhost" {
		return true
	}
	ip := net.ParseIP(trimmed)
	return ip != nil && ip.IsLoopback()
}

func normalizeCIDRList(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return []string{}, nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		if _, _, err := net.ParseCIDR(trimmed); err != nil {
			return nil, fmt.Errorf("自定义绕过网段 %q 格式无效（示例：192.168.50.0/24）", trimmed)
		}
		key := strings.ToLower(trimmed)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, trimmed)
	}
	return out, nil
}

func buildTunExcludeAddresses(settings contract.SystemSettings, extraCIDRs ...[]string) ([]string, error) {
	customCIDRs, err := normalizeCIDRList(settings.TunExcludeCIDRs)
	if err != nil {
		return nil, err
	}

	seen := make(map[string]bool)
	out := make([]string, 0, 1+len(defaultPrivateExcludeCIDRs)+len(customCIDRs))
	appendUnique := func(cidr string) {
		key := strings.ToLower(strings.TrimSpace(cidr))
		if key == "" || seen[key] {
			return
		}
		seen[key] = true
		out = append(out, strings.TrimSpace(cidr))
	}

	// Always exclude Tailscale CGNAT range so Tailscale peer traffic never loops into TUN.
	appendUnique(tailscaleCGNATCIDR)

	if settings.TunExcludePrivate {
		for _, cidr := range defaultPrivateExcludeCIDRs {
			appendUnique(cidr)
		}
	}

	for _, cidr := range customCIDRs {
		appendUnique(cidr)
	}
	for _, group := range extraCIDRs {
		for _, cidr := range group {
			appendUnique(cidr)
		}
	}
	return out, nil
}

func parseDNSServerSpec(raw, tag, detour, domainResolver string) (map[string]any, bool, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, false, errors.New("DNS 服务器地址不能为空")
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return nil, false, fmt.Errorf("DNS 地址 %q 不能包含空白字符", trimmed)
	}

	scheme := "udp"
	host := ""
	port := 0
	dnsPath := ""

	if strings.Contains(trimmed, "://") {
		u, err := url.Parse(trimmed)
		if err != nil {
			return nil, false, fmt.Errorf("无法解析 DNS 地址 %q: %w", trimmed, err)
		}
		scheme = strings.ToLower(strings.TrimSpace(u.Scheme))
		switch scheme {
		case "https", "h3", "tls", "udp", "tcp":
		default:
			return nil, false, fmt.Errorf("不支持的 DNS 协议 %q（支持 https / tls / h3 / udp / tcp）", scheme)
		}
		host = strings.TrimSpace(u.Hostname())
		if portStr := strings.TrimSpace(u.Port()); portStr != "" {
			parsedPort, err := strconv.Atoi(portStr)
			if err != nil || parsedPort <= 0 || parsedPort > 65535 {
				return nil, false, fmt.Errorf("DNS 端口 %q 无效", portStr)
			}
			port = parsedPort
		}
		if scheme == "https" || scheme == "h3" {
			dnsPath = strings.TrimSpace(u.EscapedPath())
			if dnsPath == "" || dnsPath == "/" {
				dnsPath = "/dns-query"
			}
		}
	} else {
		if strings.Contains(trimmed, "/") {
			return nil, false, fmt.Errorf("带路径的加密 DNS 地址 %q 请加上 https:// 前缀", trimmed)
		}
		if h, p, err := net.SplitHostPort(trimmed); err == nil {
			host = strings.TrimSpace(h)
			parsedPort, convErr := strconv.Atoi(strings.TrimSpace(p))
			if convErr != nil || parsedPort <= 0 || parsedPort > 65535 {
				return nil, false, fmt.Errorf("DNS 端口 %q 无效", p)
			}
			port = parsedPort
		} else {
			host = strings.Trim(trimmed, "[]")
		}
	}

	if host == "" {
		return nil, false, fmt.Errorf("DNS 地址 %q 缺少主机名或 IP", trimmed)
	}

	server := map[string]any{
		"tag":    tag,
		"type":   scheme,
		"server": host,
	}
	if port > 0 {
		server["server_port"] = port
	}
	if dnsPath != "" {
		server["path"] = dnsPath
	}
	if detour != "" {
		server["detour"] = detour
	}
	if scheme == "https" || scheme == "h3" || scheme == "tls" {
		if sni := tlsServerNameForDNSIP(host); sni != "" {
			server["tls"] = map[string]any{
				"enabled":     true,
				"server_name": sni,
			}
		}
	}

	needsBootstrap := net.ParseIP(host) == nil
	if needsBootstrap && domainResolver != "" {
		server["domain_resolver"] = domainResolver
	}

	return server, needsBootstrap, nil
}

// tlsServerNameForDNSIP returns the certificate hostname for encrypted DNS IP literals
// whose server TLS certificate omits the IPv6 address from its Subject Alternative Names.
func tlsServerNameForDNSIP(host string) string {
	switch strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]")) {
	case "2400:3200::1", "2400:3200:baba::1":
		return "dns.alidns.com"
	default:
		return ""
	}
}

func buildDNSConfig(
	mode contract.RoutingMode,
	rules []contract.Rule,
	ruleSets []map[string]any,
	availableRuleSets map[string]bool,
	settings contract.SystemSettings,
	cfDirectDomains ...[]string,
) (singBoxDNS, error) {
	effectiveCnDNS := strings.TrimSpace(settings.CnDNSServer)
	bootstrapIP := defaultBootstrapDNSIP
	if settings.ExitTransport == contract.TransportIPv6 {
		bootstrapIP = defaultBootstrapIPv6
		if effectiveCnDNS == defaultCnDoHIPv4 {
			effectiveCnDNS = defaultCnDoHIPv6
		}
	}

	cnServer, cnNeedsBootstrap, err := parseDNSServerSpec(effectiveCnDNS, dnsCNTag, "", dnsBootstrapTag)
	if err != nil {
		return singBoxDNS{}, err
	}
	proxyServer, _, err := parseDNSServerSpec(settings.ProxyDNSServer, dnsProxyTag, defaultExitTag, dnsCNTag)
	if err != nil {
		return singBoxDNS{}, err
	}

	servers := make([]map[string]any, 0, 3)
	if cnNeedsBootstrap {
		servers = append(servers, map[string]any{
			"tag":    dnsBootstrapTag,
			"type":   "udp",
			"server": bootstrapIP,
		})
	}
	servers = append(servers, cnServer, proxyServer)

	dnsFinal := dnsProxyTag
	if mode == contract.ModeDirect {
		dnsFinal = dnsCNTag
	}

	// Lock global DNS to ipv4_only only when both direct IPv6 is disabled and exit transport is strictly IPv4.
	// Otherwise allow dual-stack at the root and emit sing-box 1.14+ native predefined empty NOERROR rules for
	// AAAA/HTTPS queries on proxy-bound domains so overseas dual-stack sites never leak IPv6 onto the physical NIC.
	globalIPv4Only := !settings.DirectIPv6Enabled && settings.ExitTransport == contract.TransportIPv4
	appendDNSServerRule := func(rulesOut []map[string]any, match map[string]any, server string, ipv4Only bool) []map[string]any {
		if !globalIPv4Only && ipv4Only {
			blockV6 := make(map[string]any, len(match)+2)
			for k, v := range match {
				blockV6[k] = v
			}
			blockV6["query_type"] = []string{"AAAA", "HTTPS"}
			blockV6["action"] = "predefined"
			rulesOut = append(rulesOut, blockV6)
		}
		routeRule := make(map[string]any, len(match)+1)
		for k, v := range match {
			routeRule[k] = v
		}
		routeRule["server"] = server
		return append(rulesOut, routeRule)
	}
	directIPv4Only := !settings.DirectIPv6Enabled
	tailscaleControlIPv4Only := settings.ExitTransport == contract.TransportIPv4

	dnsRules := make([]map[string]any, 0, 16)
	dnsRules = appendDNSServerRule(dnsRules, map[string]any{"clash_mode": "Direct"}, dnsCNTag, directIPv4Only)
	dnsRules = appendDNSServerRule(dnsRules, map[string]any{"clash_mode": "Global"}, dnsProxyTag, true)
	dnsRules = appendDNSServerRule(dnsRules, map[string]any{"domain_suffix": []string{"tailscale.com", "tailscale.io"}}, dnsCNTag, tailscaleControlIPv4Only)

	// Resolve CF relay preferred domains via domestic DNS so GeoDNS optimization returns local China ISP edge IPs.
	var relayDomains []string
	for _, grp := range cfDirectDomains {
		for _, d := range grp {
			if trimmed := strings.TrimSpace(d); trimmed != "" {
				relayDomains = append(relayDomains, trimmed)
			}
		}
	}
	if len(relayDomains) > 0 {
		dnsRules = appendDNSServerRule(dnsRules, map[string]any{"domain": relayDomains}, dnsCNTag, tailscaleControlIPv4Only)
	}

	// Mirror user domain and geosite rules so custom direct/exit domains resolve on the matching DNS server.
	for _, r := range rules {
		if !r.Enabled || r.Locked {
			continue
		}
		var targetServer string
		ruleIPv4Only := true
		switch r.Action {
		case contract.ActionDirect:
			targetServer = dnsCNTag
			ruleIPv4Only = directIPv4Only
		case contract.ActionExit, contract.ActionFallbackProxy:
			targetServer = dnsProxyTag
			ruleIPv4Only = true
		default:
			continue
		}
		items := splitCSV(r.Payload)
		if len(items) == 0 {
			continue
		}
		switch r.Type {
		case contract.RuleDomainSuffix:
			dnsRules = appendDNSServerRule(dnsRules, map[string]any{"domain_suffix": items}, targetServer, ruleIPv4Only)
		case contract.RuleDomainKeyword:
			dnsRules = appendDNSServerRule(dnsRules, map[string]any{"domain_keyword": items}, targetServer, ruleIPv4Only)
		case contract.RuleSet:
			domainSets := filterDomainRuleSets(items, ruleSets, availableRuleSets)
			if len(domainSets) > 0 {
				dnsRules = appendDNSServerRule(dnsRules, map[string]any{"rule_set": domainSets}, targetServer, ruleIPv4Only)
			}
		}
	}

	dnsRules = appendDNSServerRule(dnsRules, map[string]any{"domain_suffix": []string{"cn"}}, dnsCNTag, directIPv4Only)

	if isRuleSetUsable("geosite-cn", ruleSets, availableRuleSets) {
		dnsRules = appendDNSServerRule(dnsRules, map[string]any{"rule_set": []string{"geosite-cn"}}, dnsCNTag, directIPv4Only)
	}
	if isRuleSetUsable("geosite-geolocation-!cn", ruleSets, availableRuleSets) {
		dnsRules = appendDNSServerRule(dnsRules, map[string]any{"rule_set": []string{"geosite-geolocation-!cn"}}, dnsProxyTag, true)
	}

	// For unlisted domains in Rule mode, probe via domestic DNS first and keep the answer when
	// it resolves to a domestic or private IP, avoiding overseas DNS detours for obscure domestic CDNs.
	if isRuleSetUsable("geoip-cn", ruleSets, availableRuleSets) {
		if !globalIPv4Only && directIPv4Only {
			dnsRules = append(dnsRules, map[string]any{
				"query_type": []string{"AAAA", "HTTPS"},
				"action":     "predefined",
			})
		}
		dnsRules = append(dnsRules,
			map[string]any{
				"action": "evaluate",
				"server": dnsCNTag,
			},
			map[string]any{
				"match_response": true,
				"rule_set":       []string{"geoip-cn"},
				"action":         "respond",
			},
			map[string]any{
				"match_response": true,
				"ip_is_private":  true,
				"action":         "respond",
			},
		)
	}

	// Ensure "Rule" is always registered in Clash mode-list even when starting in Global or Direct mode,
	// and suppress AAAA/HTTPS answers for unlisted overseas domains routed via dns-proxy.
	dnsRules = appendDNSServerRule(dnsRules, map[string]any{"clash_mode": "Rule"}, dnsProxyTag, true)

	globalStrategy := ""
	if globalIPv4Only {
		globalStrategy = "ipv4_only"
	}

	return singBoxDNS{
		Servers:  servers,
		Rules:    dnsRules,
		Final:    dnsFinal,
		Strategy: globalStrategy,
	}, nil
}

func isRuleSetUsable(tag string, ruleSets []map[string]any, availableRuleSets map[string]bool) bool {
	if availableRuleSets != nil && !availableRuleSets[tag] {
		return false
	}
	return hasRuleSetTag(ruleSets, tag)
}

func filterDomainRuleSets(tags []string, ruleSets []map[string]any, availableRuleSets map[string]bool) []string {
	out := make([]string, 0, len(tags))
	for _, tag := range tags {
		lower := strings.ToLower(strings.TrimSpace(tag))
		if lower == "" || strings.HasPrefix(lower, "geoip-") {
			continue
		}
		if isRuleSetUsable(tag, ruleSets, availableRuleSets) {
			out = append(out, tag)
		}
	}
	return out
}
