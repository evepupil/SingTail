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

	dnsBootstrapTag       = "dns-bootstrap"
	defaultBootstrapDNSIP = "223.5.5.5"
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

// ValidateAndNormalizeSettings validates user network tuning settings and fills defaults for omitted values.
func ValidateAndNormalizeSettings(in contract.SystemSettings) (contract.SystemSettings, error) {
	defaults := contract.DefaultSystemSettings()
	out := in.Clone()

	if out.AutoUpdateRulesDays < 0 {
		return contract.SystemSettings{}, errors.New("规则更新周期不能为负数")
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
		if _, err := buildFallbackProxyOutbound(out.FallbackProxyAddr); err != nil {
			return contract.SystemSettings{}, err
		}
	}

	return out, nil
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

func buildTunExcludeAddresses(settings contract.SystemSettings) ([]string, error) {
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

	needsBootstrap := net.ParseIP(host) == nil
	if needsBootstrap && domainResolver != "" {
		server["domain_resolver"] = domainResolver
	}

	return server, needsBootstrap, nil
}

func buildDNSConfig(
	mode contract.RoutingMode,
	rules []contract.Rule,
	ruleSets []map[string]any,
	availableRuleSets map[string]bool,
	settings contract.SystemSettings,
) (singBoxDNS, error) {
	cnServer, cnNeedsBootstrap, err := parseDNSServerSpec(settings.CnDNSServer, dnsCNTag, "", dnsBootstrapTag)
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
			"server": defaultBootstrapDNSIP,
		})
	}
	servers = append(servers, cnServer, proxyServer)

	dnsFinal := dnsProxyTag
	if mode == contract.ModeDirect {
		dnsFinal = dnsCNTag
	}

	dnsRules := []map[string]any{
		{
			"clash_mode": "Direct",
			"server":     dnsCNTag,
		},
		{
			"clash_mode": "Global",
			"server":     dnsProxyTag,
		},
		{
			"domain_suffix": []string{"tailscale.com", "tailscale.io"},
			"server":        dnsCNTag,
		},
	}

	// Mirror user domain and geosite rules so custom direct/exit domains resolve on the matching DNS server.
	for _, r := range rules {
		if !r.Enabled || r.Locked {
			continue
		}
		var targetServer string
		switch r.Action {
		case contract.ActionDirect:
			targetServer = dnsCNTag
		case contract.ActionExit, contract.ActionFallbackProxy:
			targetServer = dnsProxyTag
		default:
			continue
		}
		items := splitCSV(r.Payload)
		if len(items) == 0 {
			continue
		}
		switch r.Type {
		case contract.RuleDomainSuffix:
			dnsRules = append(dnsRules, map[string]any{
				"domain_suffix": items,
				"server":        targetServer,
			})
		case contract.RuleDomainKeyword:
			dnsRules = append(dnsRules, map[string]any{
				"domain_keyword": items,
				"server":         targetServer,
			})
		case contract.RuleSet:
			domainSets := filterDomainRuleSets(items, ruleSets, availableRuleSets)
			if len(domainSets) > 0 {
				dnsRules = append(dnsRules, map[string]any{
					"rule_set": domainSets,
					"server":   targetServer,
				})
			}
		}
	}

	dnsRules = append(dnsRules, map[string]any{
		"domain_suffix": []string{"cn"},
		"server":        dnsCNTag,
	})

	if isRuleSetUsable("geosite-cn", ruleSets, availableRuleSets) {
		dnsRules = append(dnsRules, map[string]any{
			"rule_set": []string{"geosite-cn"},
			"server":   dnsCNTag,
		})
	}
	if isRuleSetUsable("geosite-geolocation-!cn", ruleSets, availableRuleSets) {
		dnsRules = append(dnsRules, map[string]any{
			"rule_set": []string{"geosite-geolocation-!cn"},
			"server":   dnsProxyTag,
		})
	}

	// For unlisted domains in Rule mode, probe via domestic DNS first and keep the answer when
	// it resolves to a domestic or private IP, avoiding overseas DNS detours for obscure domestic CDNs.
	if isRuleSetUsable("geoip-cn", ruleSets, availableRuleSets) {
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

	// Ensure "Rule" is always registered in Clash mode-list even when starting in Global or Direct mode.
	dnsRules = append(dnsRules, map[string]any{
		"clash_mode": "Rule",
		"server":     dnsProxyTag,
	})

	return singBoxDNS{
		Servers:  servers,
		Rules:    dnsRules,
		Final:    dnsFinal,
		Strategy: "ipv4_only",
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
