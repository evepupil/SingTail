package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/singtail/singtail/internal/contract"
)

func TestGenerateSingBoxConfigComplete(t *testing.T) {
	orgs := []contract.Organization{
		{ID: "org-personal", Name: "Personal Tailnet", NodeHostname: "singtail-org-personal", StateDir: "data/ts-state-org-personal"},
		{ID: "org-studio", Name: "GolfJoy Studio", NodeHostname: "singbox-golfjoy", StateDir: "data/ts-state-org-studio"},
	}
	nodes := []contract.ExitNode{
		{ID: "ts-hk-cloud", OrgID: "org-personal", TailscaleIP: "100.91.77.63", PublicIP: "43.153.149.111", Online: true, Healthy: true},
		{ID: "ts-us-macmini", OrgID: "org-studio", TailscaleIP: "100.123.114.28", PublicIP: "68.225.25.59", Online: true, Healthy: true},
		{ID: "ts-sg-relay", OrgID: "org-studio", TailscaleIP: "100.123.45.90", Online: true, Healthy: true},
		{ID: "ts-offline", OrgID: "org-studio", TailscaleIP: "100.123.99.99", Online: false, Healthy: false},
	}
	rules := []contract.Rule{
		{ID: "r-1", Type: contract.RuleIPCIDR, Payload: "8.128.0.0/10", Action: contract.ActionDirect, Enabled: true},
		{ID: "r-2", Type: contract.RuleDomainSuffix, Payload: "netflix.com, nflxvideo.net", Action: contract.ActionFallbackProxy, Enabled: true},
		{ID: "r-3", Type: contract.RuleSet, Payload: "geosite-category-ads-all", Action: contract.ActionReject, Enabled: true},
		{ID: "r-4", Type: contract.RuleDomainKeyword, Payload: "disabled-domain", Action: contract.ActionDirect, Enabled: false},
		{ID: "r-final", Type: contract.RuleFinal, Payload: "默认兜底", Action: contract.ActionExit, Enabled: true},
	}
	providers := []contract.RuleProvider{
		{Tag: "geoip-cn", URL: "https://example.com/geoip-cn.srs"},
		{Tag: "geosite-cn", URL: "https://example.com/geosite-cn.srs"},
		{Tag: "geosite-geolocation-!cn", URL: "https://example.com/geolocation-not-cn.srs"},
		{Tag: "geosite-category-ads-all", URL: "https://example.com/ads.srs"},
	}
	settings := contract.DefaultSystemSettings()
	settings.FallbackProxyEnabled = true
	settings.FallbackProxyAddr = "127.0.0.1:7897"

	raw, err := GenerateSingBoxConfigWithOptions(orgs, nodes, "ts-sg-relay", contract.ModeRule, rules, providers, settings, ConfigOptions{
		TargetGOOS: "windows",
	})
	if err != nil {
		t.Fatalf("GenerateSingBoxConfigWithOptions failed: %v", err)
	}

	if !strings.Contains(string(raw), "\n  \"") {
		t.Fatal("expected indented JSON output")
	}

	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	// Verify experimental.clash_api.external_controller defaults to 127.0.0.1:19090
	// and cache_file is omitted so stale cached Clash modes cannot override SingTail state.
	exp := parsed["experimental"].(map[string]any)
	if _, hasCacheFile := exp["cache_file"]; hasCacheFile {
		t.Fatalf("expected experimental.cache_file to be omitted, got %+v", exp["cache_file"])
	}
	clashAPI := exp["clash_api"].(map[string]any)
	if clashAPI["external_controller"] != DefaultClashAPIAddr {
		t.Fatalf("expected external_controller %s, got %v", DefaultClashAPIAddr, clashAPI["external_controller"])
	}

	// Verify inbounds: tun + mixed
	inbounds := parsed["inbounds"].([]any)
	if len(inbounds) != 2 {
		t.Fatalf("expected 2 inbounds, got %d", len(inbounds))
	}
	tun := inbounds[0].(map[string]any)
	if tun["interface_name"] != "singtail" || int(tun["mtu"].(float64)) != DefaultTunMTU || tun["strict_route"] != false || tun["stack"] != "mixed" {
		t.Fatalf("unexpected tun inbound: %+v", tun)
	}
	if !containsString(tun["address"].([]any), "172.19.0.5/30") {
		t.Fatalf("missing tun address: %+v", tun["address"])
	}
	for _, cidr := range []string{"100.64.0.0/10", "192.168.0.0/16", "10.0.0.0/8", "172.16.0.0/12", "169.254.0.0/16", "224.0.0.0/4"} {
		if !containsString(tun["route_exclude_address"].([]any), cidr) {
			t.Fatalf("missing %s exclusion: %+v", cidr, tun["route_exclude_address"])
		}
	}
	mixed := inbounds[1].(map[string]any)
	if mixed["listen"] != "127.0.0.1" || int(mixed["listen_port"].(float64)) != DefaultMixedPort {
		t.Fatalf("unexpected mixed inbound: %+v", mixed)
	}

	// Verify DNS: DoH defaults + split dual-stack CN vs ipv4_only proxy rules + evaluate/match_response
	dns := parsed["dns"].(map[string]any)
	if _, hasGlobalStrategy := dns["strategy"]; hasGlobalStrategy {
		t.Fatalf("expected root dns.strategy omitted when DirectIPv6Enabled=true, got %v", dns["strategy"])
	}
	dnsServers := dns["servers"].([]any)
	if len(dnsServers) != 2 {
		t.Fatalf("expected 2 dns servers, got %d", len(dnsServers))
	}
	cnDNS := dnsServers[0].(map[string]any)
	if cnDNS["type"] != "https" || cnDNS["server"] != "223.5.5.5" || cnDNS["path"] != "/dns-query" {
		t.Fatalf("unexpected default CN DNS server: %+v", cnDNS)
	}
	dnsRaw := string(raw)
	for _, needle := range []string{`"223.5.5.5"`, `"1.1.1.1"`, `"tailscale.com"`, `"tailscale.io"`, `"evaluate"`, `"match_response"`, `"geoip-cn"`, `"predefined"`, `"AAAA"`} {
		if !strings.Contains(dnsRaw, needle) {
			t.Fatalf("missing expected DNS config %s", needle)
		}
	}

	// Verify 1 endpoint per organization, deterministic listen_port, and active node IP selection
	endpoints := parsed["endpoints"].([]any)
	if len(endpoints) != 2 {
		t.Fatalf("expected 2 org endpoints, got %d", len(endpoints))
	}
	ep0 := endpoints[0].(map[string]any)
	ep1 := endpoints[1].(map[string]any)
	if ep0["tag"] != "ep-org-personal" || ep0["exit_node"] != "100.91.77.63" || ep0["domain_resolver"] != "dns-cn" || ep0["hostname"] != "singtail-org-personal" || int(ep0["listen_port"].(float64)) != 41641 {
		t.Fatalf("unexpected first endpoint: %+v", ep0)
	}
	if ep1["tag"] != "ep-org-studio" || ep1["type"] != "tailscale" || ep1["state_directory"] != "data/ts-state-org-studio" || ep1["exit_node"] != "100.123.45.90" || ep1["hostname"] != "singbox-golfjoy" || int(ep1["listen_port"].(float64)) != 41642 {
		t.Fatalf("unexpected studio endpoint: %+v", ep1)
	}

	// Verify outbounds: selector + direct + fallback-proxy
	outbounds := parsed["outbounds"].([]any)
	if len(outbounds) != 3 {
		t.Fatalf("expected 3 outbounds, got %d", len(outbounds))
	}
	sel := outbounds[0].(map[string]any)
	if sel["tag"] != "默认出口" || sel["default"] != "ep-org-studio" {
		t.Fatalf("unexpected selector outbound: %+v", sel)
	}
	selOutbounds := sel["outbounds"].([]any)
	if !containsString(selOutbounds, "ep-org-personal") || !containsString(selOutbounds, "ep-org-studio") || !containsString(selOutbounds, "direct") {
		t.Fatalf("unexpected selector outbounds: %+v", selOutbounds)
	}
	fb := outbounds[2].(map[string]any)
	if fb["tag"] != "fallback-proxy" || fb["server"] != "127.0.0.1" || int(fb["server_port"].(float64)) != 7897 {
		t.Fatalf("unexpected fallback-proxy outbound: %+v", fb)
	}

	// Verify built-in process bypass and enabled rules
	route := parsed["route"].(map[string]any)
	if route["find_process"] != true {
		t.Fatalf("expected route.find_process=true, got %v", route["find_process"])
	}
	routeJSON, _ := json.Marshal(route)
	routeStr := string(routeJSON)
	for _, needle := range []string{
		"tailscaled.exe",
		"tailscale.exe",
		"verge-mihomo.exe",
		"clash-verge.exe",
		"IPNExtension",
		"43.153.149.111/32",
		"68.225.25.59/32",
		"8.128.0.0/10",
		"netflix.com",
		"fallback-proxy",
		"hijack-dns",
		"sniff",
		"clash_mode",
	} {
		if !strings.Contains(routeStr, needle) {
			t.Fatalf("route missing %q: %s", needle, routeStr)
		}
	}
	if strings.Contains(routeStr, "disabled-domain") {
		t.Fatal("disabled rule should not be emitted")
	}
	// Verify port-53 DNS hijack and private-IP bypass come before sniff (150ms).
	hijackIdx := strings.Index(routeStr, `"port":53`)
	privateIdx := strings.Index(routeStr, `"ip_is_private":true`)
	sniffIdx := strings.Index(routeStr, `"timeout":"150ms"`)
	if hijackIdx < 0 || privateIdx < 0 || sniffIdx < 0 || !(hijackIdx < privateIdx && privateIdx < sniffIdx) {
		t.Fatalf("expected port:53 -> ip_is_private -> sniff(150ms) ordering, got indices hijack=%d private=%d sniff=%d", hijackIdx, privateIdx, sniffIdx)
	}
}

func TestNetworkTuningSettingsAndValidation(t *testing.T) {
	orgs := []contract.Organization{{ID: "org-1", StateDir: "data/ts-state-org-1"}}
	nodes := []contract.ExitNode{{ID: "ts-1", OrgID: "org-1", TailscaleIP: "100.64.0.10", Online: true}}
	rules := []contract.Rule{
		{ID: "r-proc", Type: contract.RuleProcessName, Payload: "YuanShen.exe", Action: contract.ActionDirect, Enabled: true},
		{ID: "r-dom", Type: contract.RuleDomainSuffix, Payload: "example.org", Action: contract.ActionExit, Enabled: true},
	}

	// Custom tuning: MTU 1500, private exclude off + custom CIDR, system stack, sniff=0, findProcess=false,
	// domain-based CN DoH (auto bootstrap), custom proxy DoH, video P2P/PCDN block on.
	tuned := contract.DefaultSystemSettings()
	tuned.TunMTU = 1500
	tuned.TunExcludePrivate = false
	tuned.TunExcludeCIDRs = []string{"192.168.50.0/24", "10.99.0.0/16", "192.168.50.0/24"}
	tuned.TunStack = "system"
	tuned.SniffTimeoutMs = 0
	tuned.FindProcess = false
	tuned.CnDNSServer = "https://doh.pub/dns-query"
	tuned.ProxyDNSServer = "https://8.8.8.8/dns-query"
	tuned.BlockVideoP2P = true

	raw, err := GenerateSingBoxConfig(orgs, nodes, "ts-1", contract.ModeRule, rules, nil, tuned)
	if err != nil {
		t.Fatalf("GenerateSingBoxConfig with custom tuning failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}

	tun := parsed["inbounds"].([]any)[0].(map[string]any)
	if int(tun["mtu"].(float64)) != 1500 || tun["stack"] != "system" {
		t.Fatalf("unexpected tuned tun inbound: %+v", tun)
	}
	excludes := tun["route_exclude_address"].([]any)
	if len(excludes) != 3 || !containsString(excludes, "100.64.0.0/10") || !containsString(excludes, "192.168.50.0/24") || !containsString(excludes, "10.99.0.0/16") {
		t.Fatalf("unexpected route_exclude_address when TunExcludePrivate=false: %+v", excludes)
	}

	dns := parsed["dns"].(map[string]any)
	servers := dns["servers"].([]any)
	if len(servers) != 3 {
		t.Fatalf("expected bootstrap + cn + proxy DNS servers for domain-based DoH, got %d: %+v", len(servers), servers)
	}
	cnDNS := servers[1].(map[string]any)
	if cnDNS["server"] != "doh.pub" || cnDNS["domain_resolver"] != dnsBootstrapTag {
		t.Fatalf("expected doh.pub with dns-bootstrap resolver, got %+v", cnDNS)
	}
	proxyDNS := servers[2].(map[string]any)
	if proxyDNS["server"] != "8.8.8.8" || proxyDNS["type"] != "https" || proxyDNS["detour"] != defaultExitTag {
		t.Fatalf("unexpected proxy DNS server: %+v", proxyDNS)
	}

	route := parsed["route"].(map[string]any)
	if route["find_process"] != false {
		t.Fatalf("expected find_process=false, got %v", route["find_process"])
	}
	routeBytes, _ := json.Marshal(route["rules"])
	routeStr := string(routeBytes)
	if strings.Contains(routeStr, `"action":"sniff"`) {
		t.Fatalf("expected sniff rule omitted when SniffTimeoutMs=0: %s", routeStr)
	}
	if !strings.Contains(routeStr, `"port":53`) {
		t.Fatalf("expected port:53 hijack-dns retained when SniffTimeoutMs=0: %s", routeStr)
	}
	if strings.Contains(routeStr, "process_name") || strings.Contains(routeStr, "YuanShen.exe") {
		t.Fatalf("expected process_name rules omitted when FindProcess=false: %s", routeStr)
	}
	if !strings.Contains(routeStr, "3478") || !strings.Contains(routeStr, "20071") || !strings.Contains(routeStr, "mcdn.bilivideo.cn") {
		t.Fatalf("expected video P2P/PCDN reject rules when BlockVideoP2P=true: %s", routeStr)
	}

	// Verify route_exclude_address_set for TunExcludeCN across rule, direct, global, and disabled modes.
	cnProviders := []contract.RuleProvider{
		{Tag: "geoip-cn", URL: "https://example.com/geoip-cn.srs"},
		{Tag: "geosite-cn", URL: "https://example.com/geosite-cn.srs"},
	}
	cnEnabledSettings := contract.DefaultSystemSettings()
	for _, tc := range []struct {
		name     string
		mode     contract.RoutingMode
		exclude  bool
		wantAttr bool
	}{
		{name: "rule_enabled", mode: contract.ModeRule, exclude: true, wantAttr: true},
		{name: "direct_enabled", mode: contract.ModeDirect, exclude: true, wantAttr: true},
		{name: "global_enabled_must_not_exclude", mode: contract.ModeGlobal, exclude: true, wantAttr: false},
		{name: "rule_disabled", mode: contract.ModeRule, exclude: false, wantAttr: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := cnEnabledSettings.Clone()
			s.TunExcludeCN = tc.exclude
			b, err := GenerateSingBoxConfig(orgs, nodes, "ts-1", tc.mode, rules, cnProviders, s)
			if err != nil {
				t.Fatalf("GenerateSingBoxConfig(%s) failed: %v", tc.name, err)
			}
			var doc map[string]any
			if err := json.Unmarshal(b, &doc); err != nil {
				t.Fatalf("unmarshal(%s): %v", tc.name, err)
			}
			tunIn := doc["inbounds"].([]any)[0].(map[string]any)
			rawSets, exists := tunIn["route_exclude_address_set"]
			if tc.wantAttr {
				if !exists {
					t.Fatalf("expected route_exclude_address_set in %s", tc.name)
				}
				sets := rawSets.([]any)
				if len(sets) != 1 || sets[0] != "geoip-cn" {
					t.Fatalf("unexpected route_exclude_address_set in %s: %+v", tc.name, sets)
				}
			} else if exists {
				t.Fatalf("expected no route_exclude_address_set in %s, got %+v", tc.name, rawSets)
			}
		})
	}

	// Validation failure cases.
	badCases := []struct {
		name   string
		mutate func(*contract.SystemSettings)
	}{
		{"mtu too small", func(s *contract.SystemSettings) { s.TunMTU = 1200 }},
		{"mtu too large", func(s *contract.SystemSettings) { s.TunMTU = 1600 }},
		{"bad stack", func(s *contract.SystemSettings) { s.TunStack = "tun2socks" }},
		{"bad cidr", func(s *contract.SystemSettings) { s.TunExcludeCIDRs = []string{"not-a-cidr"} }},
		{"negative sniff", func(s *contract.SystemSettings) { s.SniffTimeoutMs = -10 }},
		{"sniff too large", func(s *contract.SystemSettings) { s.SniffTimeoutMs = 5000 }},
		{"bad cn dns", func(s *contract.SystemSettings) { s.CnDNSServer = "ftp://223.5.5.5" }},
		{"bad proxy dns", func(s *contract.SystemSettings) { s.ProxyDNSServer = "1.1.1.1/dns-query" }},
		{"bad exit transport", func(s *contract.SystemSettings) { s.ExitTransport = "ipv5" }},
	}
	for _, tc := range badCases {
		s := contract.DefaultSystemSettings()
		tc.mutate(&s)
		if _, err := ValidateAndNormalizeSettings(s); err == nil {
			t.Fatalf("expected validation error for case %q, got nil", tc.name)
		}
	}
}

func TestGeneratedTuningConfigsPassSingBoxCheck(t *testing.T) {
	binCandidates := []string{
		FindSingBoxBinary(),
		filepath.Join("..", "..", "dist", "SingTail-windows-amd64-portable-latest", "bin", "sing-box.exe"),
		filepath.Join("..", "..", "dist", "SingTail-windows-amd64-portable", "bin", "sing-box.exe"),
	}
	binPath := ""
	for _, c := range binCandidates {
		if c != "" {
			if st, err := os.Stat(c); err == nil && !st.IsDir() {
				binPath = c
				break
			}
		}
	}
	if binPath == "" {
		t.Skip("sing-box binary not present in test environment")
	}

	rulesDir := filepath.Join("..", "..", "dist", "SingTail-windows-amd64-portable", "rules")
	if absDir, err := filepath.Abs(rulesDir); err == nil {
		rulesDir = absDir
	}
	if st, err := os.Stat(rulesDir); err != nil || !st.IsDir() {
		rulesDir = ""
	}

	orgs := []contract.Organization{
		{ID: "org-check", Name: "Check Org", StateDir: filepath.ToSlash(filepath.Join(t.TempDir(), "ts-state-check"))},
	}
	nodes := []contract.ExitNode{
		{ID: "ts-1", OrgID: "org-check", TailscaleIP: "100.64.0.10", PublicIP: "43.153.149.111", Online: true, Healthy: true},
	}
	rules := []contract.Rule{
		{ID: "r-1", Type: contract.RuleProcessName, Payload: "YuanShen.exe", Action: contract.ActionDirect, Enabled: true},
		{ID: "r-2", Type: contract.RuleDomainSuffix, Payload: "openai.com", Action: contract.ActionExit, Enabled: true},
		{ID: "r-3", Type: contract.RuleSet, Payload: "geosite-cn, geoip-cn", Action: contract.ActionDirect, Enabled: true},
		{ID: "r-final", Type: contract.RuleFinal, Payload: "默认兜底", Action: contract.ActionExit, Enabled: true},
	}
	providers := []contract.RuleProvider{
		{Tag: "geoip-cn", URL: "https://example.com/geoip-cn.srs"},
		{Tag: "geosite-cn", URL: "https://example.com/geosite-cn.srs"},
		{Tag: "geosite-geolocation-!cn", URL: "https://example.com/geolocation-not-cn.srs"},
	}

	profiles := []struct {
		name     string
		mode     contract.RoutingMode
		settings contract.SystemSettings
	}{
		{
			name:     "default-weak-network",
			mode:     contract.ModeRule,
			settings: contract.DefaultSystemSettings(),
		},
		{
			name:     "global-startup-retains-rule-mode",
			mode:     contract.ModeGlobal,
			settings: contract.DefaultSystemSettings(),
		},
		{
			name:     "direct-startup-retains-rule-mode",
			mode:     contract.ModeDirect,
			settings: contract.DefaultSystemSettings(),
		},
		{
			name: "doh-pub-zero-sniff-no-process-block-p2p",
			mode: contract.ModeRule,
			settings: func() contract.SystemSettings {
				s := contract.DefaultSystemSettings()
				s.TunMTU = 1500
				s.TunStack = "system"
				s.TunExcludeCIDRs = []string{"192.168.50.0/24"}
				s.SniffTimeoutMs = 0
				s.FindProcess = false
				s.CnDNSServer = "https://doh.pub/dns-query"
				s.ProxyDNSServer = "https://8.8.8.8/dns-query"
				s.BlockVideoP2P = true
				return s
			}(),
		},
		{
			name: "gvisor-udp-dns-domain-proxy-dns",
			mode: contract.ModeRule,
			settings: func() contract.SystemSettings {
				s := contract.DefaultSystemSettings()
				s.TunMTU = 1280
				s.TunExcludePrivate = false
				s.TunStack = "gvisor"
				s.SniffTimeoutMs = 300
				s.CnDNSServer = "119.29.29.29"
				s.ProxyDNSServer = "https://dns.google/dns-query"
				return s
			}(),
		},
		{
			name: "exit-transport-ipv6-auto-alidns-v6",
			mode: contract.ModeRule,
			settings: func() contract.SystemSettings {
				s := contract.DefaultSystemSettings()
				s.ExitTransport = contract.TransportIPv6
				s.DirectIPv6Enabled = true
				return s
			}(),
		},
		{
			name: "exit-transport-ipv4-strict-v4-dns",
			mode: contract.ModeRule,
			settings: func() contract.SystemSettings {
				s := contract.DefaultSystemSettings()
				s.ExitTransport = contract.TransportIPv4
				s.DirectIPv6Enabled = false
				return s
			}(),
		},
		{
			name: "mixed-proxy-rule-default-port",
			mode: contract.ModeRule,
			settings: func() contract.SystemSettings {
				s := contract.DefaultSystemSettings()
				s.ProxyMode = contract.ProxyModeMixed
				return s
			}(),
		},
		{
			name: "mixed-proxy-global-custom-port",
			mode: contract.ModeGlobal,
			settings: func() contract.SystemSettings {
				s := contract.DefaultSystemSettings()
				s.ProxyMode = contract.ProxyModeMixed
				s.MixedPort = 18900
				s.AutoSystemProxy = true
				return s
			}(),
		},
	}

	for _, p := range profiles {
		t.Run(p.name, func(t *testing.T) {
			dataDir := t.TempDir()
			raw, err := GenerateSingBoxConfigWithOptions(orgs, nodes, "ts-1", p.mode, rules, providers, p.settings, ConfigOptions{
				DataDir:  dataDir,
				RulesDir: rulesDir,
			})
			if err != nil {
				t.Fatalf("GenerateSingBoxConfigWithOptions(%s) failed: %v", p.name, err)
			}
			cfgPath := filepath.Join(dataDir, "sing-box-check.json")
			if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}
			out, err := exec.Command(binPath, "check", "-D", dataDir, "-c", cfgPath).CombinedOutput()
			if err != nil {
				t.Fatalf("sing-box check failed for %s: %v\noutput:\n%s\nconfig:\n%s", p.name, err, string(out), string(raw))
			}
		})
	}
}

func TestGenerateSingBoxConfigDarwinAndRuleSetFiltering(t *testing.T) {
	rulesDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(rulesDir, "geosite-cn.srs"), []byte("SRS_MOCK_BYTES"), 0o644); err != nil {
		t.Fatalf("write mock srs: %v", err)
	}

	orgs := []contract.Organization{{ID: "org-1", StateDir: "data/ts-state-org-1"}}
	nodes := []contract.ExitNode{{ID: "ts-1", OrgID: "org-1", TailscaleIP: "100.64.0.10", Online: true}}
	providers := []contract.RuleProvider{
		{Tag: "geosite-cn", URL: "https://example.com/geosite-cn.srs"},
		{Tag: "geosite-missing", URL: "https://example.com/missing.srs"},
	}
	rules := []contract.Rule{
		{ID: "r-present", Type: contract.RuleSet, Payload: "geosite-cn, geosite-missing", Action: contract.ActionDirect, Enabled: true},
		{ID: "r-absent", Type: contract.RuleSet, Payload: "geosite-missing", Action: contract.ActionReject, Enabled: true},
	}

	raw, err := GenerateSingBoxConfigWithOptions(orgs, nodes, "ts-1", contract.ModeRule, rules, providers, contract.SystemSettings{}, ConfigOptions{
		RulesDir:   rulesDir,
		TargetGOOS: "darwin",
	})
	if err != nil {
		t.Fatalf("GenerateSingBoxConfigWithOptions failed: %v", err)
	}

	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}

	tun := parsed["inbounds"].([]any)[0].(map[string]any)
	if _, hasInterfaceName := tun["interface_name"]; hasInterfaceName {
		t.Fatalf("darwin tun inbound must not specify interface_name, got %v", tun["interface_name"])
	}

	route := parsed["route"].(map[string]any)
	ruleSets := route["rule_set"].([]any)
	if len(ruleSets) != 1 {
		t.Fatalf("expected 1 existing local rule_set, got %d", len(ruleSets))
	}
	rs0 := ruleSets[0].(map[string]any)
	if rs0["tag"] != "geosite-cn" || rs0["type"] != "local" {
		t.Fatalf("unexpected local rule_set: %+v", rs0)
	}

	routeJSON, _ := json.Marshal(route["rules"])
	if strings.Contains(string(routeJSON), "geosite-missing") {
		t.Fatalf("missing rule_set tag leaked into route rules: %s", string(routeJSON))
	}
}

func TestGenerateSingBoxConfigModesAndDisabledFallback(t *testing.T) {
	orgs := []contract.Organization{{ID: "org-1", StateDir: "data/ts-state-org-1"}}
	nodes := []contract.ExitNode{{ID: "ts-1", OrgID: "org-1", TailscaleIP: "100.64.0.10", Online: true}}

	raw, err := GenerateSingBoxConfig(orgs, nodes, "ts-1", contract.ModeDirect, nil, nil, contract.SystemSettings{FallbackProxyEnabled: false})
	if err != nil {
		t.Fatalf("GenerateSingBoxConfig failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	outbounds := parsed["outbounds"].([]any)
	if len(outbounds) != 2 {
		t.Fatalf("expected 2 outbounds when fallback disabled, got %d", len(outbounds))
	}
	route := parsed["route"].(map[string]any)
	if route["final"] != "direct" {
		t.Fatalf("expected direct final in ModeDirect, got %v", route["final"])
	}
}

func TestGlobalAndDirectStartupRetainRuleModeForHotSwitch(t *testing.T) {
	orgs := []contract.Organization{{ID: "org-1", StateDir: "data/ts-state-org-1"}}
	nodes := []contract.ExitNode{{ID: "ts-1", OrgID: "org-1", TailscaleIP: "100.64.0.10", Online: true}}
	rules := []contract.Rule{
		{ID: "r-proc", Type: contract.RuleProcessName, Payload: "YuanShen.exe", Action: contract.ActionDirect, Enabled: true},
		{ID: "r-dom", Type: contract.RuleDomainSuffix, Payload: "openai.com", Action: contract.ActionExit, Enabled: true},
		{ID: "r-set", Type: contract.RuleSet, Payload: "geosite-cn, geoip-cn", Action: contract.ActionDirect, Enabled: true},
	}
	providers := []contract.RuleProvider{
		{Tag: "geoip-cn", URL: "https://example.com/geoip-cn.srs"},
		{Tag: "geosite-cn", URL: "https://example.com/geosite-cn.srs"},
		{Tag: "geosite-geolocation-!cn", URL: "https://example.com/geolocation-not-cn.srs"},
	}

	for _, mode := range []contract.RoutingMode{contract.ModeGlobal, contract.ModeDirect} {
		t.Run(string(mode), func(t *testing.T) {
			raw, err := GenerateSingBoxConfig(orgs, nodes, "ts-1", mode, rules, providers, contract.DefaultSystemSettings())
			if err != nil {
				t.Fatalf("GenerateSingBoxConfig(%s) failed: %v", mode, err)
			}
			var parsed map[string]any
			if err := json.Unmarshal(raw, &parsed); err != nil {
				t.Fatalf("invalid json: %v", err)
			}

			dns := parsed["dns"].(map[string]any)
			dnsRaw, _ := json.Marshal(dns["rules"])
			dnsStr := string(dnsRaw)
			for _, needle := range []string{`"clash_mode":"Rule"`, `"clash_mode":"Global"`, `"clash_mode":"Direct"`, `"evaluate"`, `"match_response"`} {
				if !strings.Contains(dnsStr, needle) {
					t.Fatalf("mode %s DNS rules missing %s: %s", mode, needle, dnsStr)
				}
			}

			route := parsed["route"].(map[string]any)
			routeRaw, _ := json.Marshal(route["rules"])
			routeStr := string(routeRaw)
			for _, needle := range []string{`"clash_mode":"Rule"`, `"clash_mode":"Global"`, `"clash_mode":"Direct"`, `"YuanShen.exe"`, `"openai.com"`, `"geosite-cn"`, `"geosite-geolocation-!cn"`} {
				if !strings.Contains(routeStr, needle) {
					t.Fatalf("mode %s route rules missing %s: %s", mode, needle, routeStr)
				}
			}
		})
	}
}

func TestGenerateSingBoxConfigFinalRejectAndHTTPSFallbackTLS(t *testing.T) {
	orgs := []contract.Organization{{ID: "org-1", StateDir: "data/ts-state-org-1"}}
	nodes := []contract.ExitNode{{ID: "ts-1", OrgID: "org-1", TailscaleIP: "100.64.0.10", Online: true}}
	rules := []contract.Rule{
		{ID: "r-final", Type: contract.RuleFinal, Payload: "默认兜底", Action: contract.ActionReject, Enabled: true},
		{ID: "r-allow", Type: contract.RuleDomainSuffix, Payload: "example.com", Action: contract.ActionDirect, Enabled: true},
	}
	settings := contract.SystemSettings{
		FallbackProxyEnabled: true,
		FallbackProxyAddr:    "https://proxy.example.com:8443",
	}

	raw, err := GenerateSingBoxConfig(orgs, nodes, "ts-1", contract.ModeRule, rules, nil, settings)
	if err != nil {
		t.Fatalf("GenerateSingBoxConfig failed: %v", err)
	}

	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}

	outbounds := parsed["outbounds"].([]any)
	fb := outbounds[2].(map[string]any)
	if fb["type"] != "http" || fb["server"] != "proxy.example.com" || int(fb["server_port"].(float64)) != 8443 {
		t.Fatalf("unexpected https fallback-proxy outbound: %+v", fb)
	}
	tlsCfg, ok := fb["tls"].(map[string]any)
	if !ok || tlsCfg["enabled"] != true {
		t.Fatalf("expected tls.enabled=true for https fallback proxy, got %+v", fb["tls"])
	}

	route := parsed["route"].(map[string]any)
	routeRules := route["rules"].([]any)
	lastRule := routeRules[len(routeRules)-1].(map[string]any)
	if len(lastRule) != 1 || lastRule["action"] != "reject" {
		t.Fatalf("expected trailing catch-all reject rule for RuleFinal ActionReject, got %+v", lastRule)
	}
}

func TestFetchClashConnectionsParsingAndDeltaRate(t *testing.T) {
	callCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/connections" {
			http.NotFound(w, r)
			return
		}
		callCount++
		dl := int64(10240)
		if callCount >= 2 {
			dl = 10240 + 20480
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"downloadTotal": 307200,
			"uploadTotal": 10240,
			"connections": [
				{
					"id": "conn-1",
					"metadata": {
						"network": "tcp",
						"destinationIP": "140.82.114.4",
						"destinationPort": "443",
						"host": "github.com",
						"processPath": "C:\\Program Files\\Google\\Chrome\\Application\\chrome.exe"
					},
					"upload": 1024,
					"download": ` + jsonNumber(dl) + `,
					"start": "2026-11-27T10:00:00Z",
					"chains": ["默认出口", "ep-org-studio"],
					"rule": "domain_suffix",
					"rulePayload": "github.com"
				},
				{
					"id": "conn-2",
					"metadata": {
						"network": "udp",
						"destinationIP": "223.5.5.5",
						"destinationPort": 53,
						"host": "",
						"process": "curl"
					},
					"upload": 100,
					"download": 400,
					"start": "2026-11-27T10:00:01Z",
					"chains": ["direct"],
					"rule": "rule_set",
					"rulePayload": "geosite-cn"
				}
			]
		}`))
	}))
	defer srv.Close()

	sampler := NewClashSampler()
	snap1, err := sampler.Fetch(srv.URL)
	if err != nil {
		t.Fatalf("first Fetch failed: %v", err)
	}
	if snap1.DownloadTotal != 307200 || snap1.UploadTotal != 10240 || len(snap1.Connections) != 2 {
		t.Fatalf("unexpected first snapshot: %+v", snap1)
	}
	c0 := snap1.Connections[0]
	if c0.Process != "chrome.exe" || c0.Host != "github.com" || c0.Port != 443 || c0.Network != "TCP" {
		t.Fatalf("unexpected parsed conn-1: %+v", c0)
	}
	if c0.RouteAction != contract.ActionExit || c0.MatchedRule != "DOMAIN · github.com" {
		t.Fatalf("unexpected conn-1 routing: %+v", c0)
	}
	c1 := snap1.Connections[1]
	if c1.Host != "223.5.5.5" || c1.Port != 53 || c1.Network != "UDP" || c1.RouteAction != contract.ActionDirect || c1.MatchedRule != "geosite-cn" {
		t.Fatalf("unexpected parsed conn-2: %+v", c1)
	}

	time.Sleep(30 * time.Millisecond)
	snap2, err := sampler.Fetch(srv.URL)
	if err != nil {
		t.Fatalf("second Fetch failed: %v", err)
	}
	if snap2.Connections[0].DownKBps <= 0 {
		t.Fatalf("expected positive DownKBps delta on second poll, got %v", snap2.Connections[0].DownKBps)
	}
}

func jsonNumber(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

type blockingProber struct {
	started chan struct{}
	release chan struct{}
	ip      string
	err     error
}

func (b *blockingProber) ProbePublicIP(ctx context.Context, _ string, _ contract.ExitNode) (string, error) {
	if b.started != nil {
		close(b.started)
	}
	if b.release != nil {
		select {
		case <-b.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return b.ip, b.err
}

func TestSwitchExitSuccessAndVerifyingState(t *testing.T) {
	prober := &blockingProber{
		started: make(chan struct{}),
		release: make(chan struct{}),
		ip:      "43.153.82.19",
	}
	ctrl := NewController(prober, true, contract.ModeRule, "ts-us-macmini", false)
	allNodes := []contract.ExitNode{
		{ID: "ts-us-macmini", Label: "洛杉矶 Mac mini", PublicIP: "68.225.41.109", Online: true, Healthy: true},
		{ID: "ts-hk-cloud", Label: "香港轻量云", PublicIP: "43.153.82.19", Online: true, Healthy: true},
	}

	done := make(chan struct{})
	var gotID string
	var gotIP string
	var gotNotice *contract.BannerNotice
	var gotErr error
	go func() {
		defer close(done)
		gotID, gotIP, gotNotice, gotErr = ctrl.SwitchExitAndProbe(context.Background(), allNodes[1], allNodes, true, "127.0.0.1:7899")
	}()

	<-prober.started
	_, _, activeDuring, verifyingDuring, noticeDuring := ctrl.State()
	if activeDuring != "ts-us-macmini" || verifyingDuring != "ts-hk-cloud" {
		t.Fatalf("unexpected state during verification: active=%s verifying=%s", activeDuring, verifyingDuring)
	}
	if noticeDuring == nil || noticeDuring.Kind != "verifying" {
		t.Fatalf("expected verifying notice during probe, got %+v", noticeDuring)
	}

	close(prober.release)
	<-done

	if gotErr != nil || gotID != "ts-hk-cloud" || gotIP != "43.153.82.19" || gotNotice != nil {
		t.Fatalf("unexpected switch result: id=%s ip=%s notice=%+v err=%v", gotID, gotIP, gotNotice, gotErr)
	}

	_, _, activeAfter, verifyingAfter, noticeAfter := ctrl.State()
	if activeAfter != "ts-hk-cloud" || verifyingAfter != "" || noticeAfter != nil {
		t.Fatalf("unexpected state after switch: active=%s verifying=%s notice=%+v", activeAfter, verifyingAfter, noticeAfter)
	}
}

func TestSwitchExitTimeoutRollback(t *testing.T) {
	prober := NewDefaultProber(false)
	ctrl := NewController(prober, true, contract.ModeRule, "ts-hk-cloud", false)

	allNodes := []contract.ExitNode{
		{ID: "ts-hk-cloud", Label: "香港轻量云", PublicIP: "43.153.82.19", Online: true, Healthy: true},
		{ID: "ts-us-broken", Label: "圣何塞节点", PublicIP: "203.0.113.88", Online: true, Healthy: false},
	}

	activeID, notice, err := ctrl.SwitchExit(context.Background(), allNodes[1], allNodes, true, "127.0.0.1:7899")
	if err == nil {
		t.Fatal("expected error when switching to unhealthy node")
	}
	if activeID != "ts-hk-cloud" {
		t.Fatalf("expected rollback to ts-hk-cloud, got %s", activeID)
	}
	expectedText := "圣何塞节点 连通核验超时，已回滚至 香港轻量云 (43.153.82.19)"
	if notice == nil || notice.Kind != "rollback" || notice.Text != expectedText {
		t.Fatalf("unexpected rollback notice: %+v", notice)
	}

	ctrl.ClearBanner()
	_, _, _, _, cleared := ctrl.State()
	if cleared != nil {
		t.Fatalf("expected cleared banner, got %+v", cleared)
	}

	if ctrl.IsTunPending() {
		t.Fatal("expected IsTunPending=false initially")
	}
	ctrl.SetTunPending(true)
	if !ctrl.IsTunPending() {
		t.Fatal("expected IsTunPending=true after SetTunPending(true)")
	}
	ctrl.SetTunPending(false)
	if ctrl.IsTunPending() {
		t.Fatal("expected IsTunPending=false after SetTunPending(false)")
	}
}

func TestSwitchExitSkipVerifyAndContextTimeout(t *testing.T) {
	prober := &blockingProber{
		started: make(chan struct{}),
		release: make(chan struct{}),
		err:     errors.New("unreachable"),
	}
	ctrl := NewController(prober, false, contract.ModeRule, "ts-hk-cloud", false)
	allNodes := []contract.ExitNode{
		{ID: "ts-hk-cloud", Label: "香港轻量云", PublicIP: "43.153.82.19", Online: true, Healthy: true},
		{ID: "ts-jp-tokyo", Label: "东京软路由", PublicIP: "172.104.92.77", Online: true, Healthy: true},
	}

	activeID, notice, err := ctrl.SwitchExit(context.Background(), allNodes[1], allNodes, false, "")
	if err != nil || activeID != "ts-jp-tokyo" || notice != nil {
		t.Fatalf("unexpected skip-verify result: id=%s notice=%+v err=%v", activeID, notice, err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	rolledID, rbNotice, rbErr := ctrl.SwitchExit(ctx, allNodes[0], allNodes, true, "")
	if rbErr == nil || rolledID != "ts-jp-tokyo" || rbNotice == nil || rbNotice.Kind != "rollback" {
		t.Fatalf("expected timeout rollback, got id=%s notice=%+v err=%v", rolledID, rbNotice, rbErr)
	}
}

func TestConnectionsProductionEmptyVsDemoMode(t *testing.T) {
	prodCtrl := NewController(nil, false, contract.ModeRule, "", false)
	if got := prodCtrl.ListConnections(contract.ExitNode{}); len(got) != 0 {
		t.Fatalf("expected 0 connections in production mode, got %d", len(got))
	}

	demoCtrl := NewController(nil, true, contract.ModeRule, "ts-us-macmini", true)
	conns := demoCtrl.ListConnections(contract.ExitNode{ID: "ts-hk-cloud", LatencyMs: 34})

	seen := make(map[string]contract.LiveConnection, len(conns))
	for _, c := range conns {
		seen[c.Process] = c
	}
	for _, proc := range []string{"Cursor.exe", "chrome.exe", "YuanShen.exe", "Code.exe", "verge-mihomo.exe"} {
		if _, ok := seen[proc]; !ok {
			t.Fatalf("missing expected connection for %s", proc)
		}
	}
	mihomo := seen["verge-mihomo.exe"]
	if mihomo.MatchedRule != "PROCESS · verge-mihomo.exe" || mihomo.RouteAction != contract.ActionDirect {
		t.Fatalf("unexpected verge-mihomo.exe connection: %+v", mihomo)
	}

	demoCtrl.ApplyQuickRuleToConn("c-101", "DOMAIN · api.anthropic.com", contract.ActionDirect)
	updated := demoCtrl.ListConnections(contract.ExitNode{})
	for _, c := range updated {
		if c.ID == "c-101" {
			if c.MatchedRule != "DOMAIN · api.anthropic.com" || c.RouteAction != contract.ActionDirect {
				t.Fatalf("quick rule not applied: %+v", c)
			}
			return
		}
	}
	t.Fatal("c-101 not found")
}

func TestControllerConcurrency(t *testing.T) {
	ctrl := NewController(NewDefaultProber(false), true, contract.ModeRule, "ts-hk-cloud", true)
	nodes := []contract.ExitNode{
		{ID: "ts-hk-cloud", Label: "香港轻量云", PublicIP: "43.153.82.19", LatencyMs: 34, Online: true, Healthy: true},
		{ID: "ts-jp-tokyo", Label: "东京软路由", PublicIP: "172.104.92.77", LatencyMs: 62, Online: true, Healthy: true},
	}

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ctrl.SetTun(idx%2 == 0)
			ctrl.SetMode(contract.ModeRule)
			_, _, _, _, _ = ctrl.State()
			_ = ctrl.ListConnections(nodes[idx%2])
			ctrl.ApplyQuickRuleToConn("c-102", "FINAL", contract.ActionExit)
			_, _, _ = ctrl.SwitchExit(context.Background(), nodes[idx%2], nodes, true, "127.0.0.1:7899")
		}(i)
	}
	wg.Wait()
}

func containsString(items []any, target string) bool {
	for _, item := range items {
		if s, ok := item.(string); ok && s == target {
			return true
		}
	}
	return false
}

func TestExitTransportModesAndTransportGuard(t *testing.T) {
	orgs := []contract.Organization{{ID: "org-v6", StateDir: "data/ts-state-org-v6"}}
	nodes := []contract.ExitNode{{ID: "ts-v6", OrgID: "org-v6", TailscaleIP: "100.64.0.22", Online: true, IPv6Capable: true}}

	// 1. TransportIPv6 upgrades default 223.5.5.5 DoH to AliDNS IPv6 DoH and sets endpoint domain_resolver to prefer_ipv6.
	v6Settings := contract.DefaultSystemSettings()
	v6Settings.ExitTransport = contract.TransportIPv6
	rawV6, err := GenerateSingBoxConfigWithOptions(orgs, nodes, "ts-v6", contract.ModeRule, nil, nil, v6Settings, ConfigOptions{
		EndpointPorts: map[string]uint16{"org-v6": 41699},
	})
	if err != nil {
		t.Fatalf("GenerateSingBoxConfig(ipv6) failed: %v", err)
	}
	var docV6 map[string]any
	if err := json.Unmarshal(rawV6, &docV6); err != nil {
		t.Fatalf("unmarshal v6 config: %v", err)
	}
	dnsServers := docV6["dns"].(map[string]any)["servers"].([]any)
	cnSrv := dnsServers[0].(map[string]any)
	if cnSrv["server"] != "2400:3200::1" || cnSrv["type"] != "https" {
		t.Fatalf("expected AliDNS IPv6 DoH upgrade in TransportIPv6, got %+v", cnSrv)
	}
	cnTLS, ok := cnSrv["tls"].(map[string]any)
	if !ok || cnTLS["enabled"] != true || cnTLS["server_name"] != "dns.alidns.com" {
		t.Fatalf("expected AliDNS IPv6 DoH TLS SNI dns.alidns.com, got %+v", cnSrv["tls"])
	}
	epV6 := docV6["endpoints"].([]any)[0].(map[string]any)
	if int(epV6["listen_port"].(float64)) != 41699 {
		t.Fatalf("expected custom endpoint listen_port 41699, got %v", epV6["listen_port"])
	}
	drV6, ok := epV6["domain_resolver"].(map[string]any)
	if !ok || drV6["server"] != "dns-cn" || drV6["strategy"] != "prefer_ipv6" {
		t.Fatalf("expected domain_resolver prefer_ipv6 object, got %+v", epV6["domain_resolver"])
	}

	// Domain-based CN DoH under TransportIPv6 should use IPv6 bootstrap DNS.
	v6DomainDoH := v6Settings.Clone()
	v6DomainDoH.CnDNSServer = "https://dns.alidns.com/dns-query"
	rawV6Boot, err := GenerateSingBoxConfig(orgs, nodes, "ts-v6", contract.ModeRule, nil, nil, v6DomainDoH)
	if err != nil {
		t.Fatalf("GenerateSingBoxConfig(ipv6 domain DoH) failed: %v", err)
	}
	var docV6Boot map[string]any
	_ = json.Unmarshal(rawV6Boot, &docV6Boot)
	bootSrv := docV6Boot["dns"].(map[string]any)["servers"].([]any)[0].(map[string]any)
	if bootSrv["tag"] != dnsBootstrapTag || bootSrv["server"] != "2400:3200::1" {
		t.Fatalf("expected IPv6 bootstrap DNS 2400:3200::1, got %+v", bootSrv)
	}

	// 2. TransportIPv4 + DirectIPv6Enabled=false locks global DNS to ipv4_only and endpoint domain_resolver to ipv4_only.
	v4Settings := contract.DefaultSystemSettings()
	v4Settings.ExitTransport = contract.TransportIPv4
	v4Settings.DirectIPv6Enabled = false
	rawV4, err := GenerateSingBoxConfig(orgs, nodes, "ts-v6", contract.ModeRule, nil, nil, v4Settings)
	if err != nil {
		t.Fatalf("GenerateSingBoxConfig(ipv4) failed: %v", err)
	}
	var docV4 map[string]any
	_ = json.Unmarshal(rawV4, &docV4)
	if docV4["dns"].(map[string]any)["strategy"] != "ipv4_only" {
		t.Fatalf("expected global dns.strategy=ipv4_only, got %v", docV4["dns"].(map[string]any)["strategy"])
	}
	epV4 := docV4["endpoints"].([]any)[0].(map[string]any)
	drV4, ok := epV4["domain_resolver"].(map[string]any)
	if !ok || drV4["strategy"] != "ipv4_only" {
		t.Fatalf("expected domain_resolver ipv4_only object, got %+v", epV4["domain_resolver"])
	}

	// 3. Verify Windows & macOS TransportGuard command generation and cleanup.
	type recordedCall struct {
		stdin string
		name  string
		args  []string
	}
	var winCalls []recordedCall
	winGuard := newTransportGuardForTest("windows", func(_ context.Context, stdin, name string, args ...string) ([]byte, error) {
		winCalls = append(winCalls, recordedCall{stdin: stdin, name: name, args: append([]string(nil), args...)})
		return nil, nil
	})
	if err := winGuard.Apply(context.Background(), `C:\Program Files\SingTail\bin\sing-box.exe`, contract.TransportIPv6, []uint16{41642, 41641}); err != nil {
		t.Fatalf("winGuard.Apply(ipv6) failed: %v", err)
	}
	if len(winCalls) != 3 {
		t.Fatalf("expected delete + out + in netsh calls, got %d: %+v", len(winCalls), winCalls)
	}
	outArgs := strings.Join(winCalls[1].args, " ")
	if !strings.Contains(outArgs, "localport=41641,41642") || !strings.Contains(outArgs, "remoteip="+windowsIPv4BlockRanges) || !strings.Contains(outArgs, "dir=out") {
		t.Fatalf("unexpected Windows IPv6-only firewall args: %s", outArgs)
	}

	winCalls = nil
	if err := winGuard.Apply(context.Background(), `C:\Program Files\SingTail\bin\sing-box.exe`, contract.TransportAuto, []uint16{41641}); err != nil {
		t.Fatalf("winGuard.Apply(auto) failed: %v", err)
	}
	if len(winCalls) != 1 || !strings.Contains(strings.Join(winCalls[0].args, " "), "delete rule") {
		t.Fatalf("expected TransportAuto to only delete firewall rule, got %+v", winCalls)
	}

	var darwinCalls []recordedCall
	darwinGuard := newTransportGuardForTest("darwin", func(_ context.Context, stdin, name string, args ...string) ([]byte, error) {
		darwinCalls = append(darwinCalls, recordedCall{stdin: stdin, name: name, args: append([]string(nil), args...)})
		return nil, nil
	})
	if err := darwinGuard.Apply(context.Background(), "/Applications/SingTail.app/Contents/Resources/bin/sing-box", contract.TransportIPv4, []uint16{41641}); err != nil {
		t.Fatalf("darwinGuard.Apply(ipv4) failed: %v", err)
	}
	if len(darwinCalls) != 1 || !strings.Contains(darwinCalls[0].stdin, "inet6 proto udp") || !strings.Contains(darwinCalls[0].stdin, "41641") {
		t.Fatalf("unexpected darwin pf rules: %+v", darwinCalls)
	}

	// 4. Verify Windows Firewall disabled detection (English & Chinese netsh output).
	winWarnGuard := newTransportGuardForTest("windows", func(_ context.Context, _ string, _ string, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "show currentprofile state") {
			return []byte("Private Profile Settings:\nState OFF\n\nPublic Profile Settings:\nState OFF\n"), nil
		}
		return nil, nil
	}).(transportGuardWarningChecker)
	if warn := winWarnGuard.CheckWarning(context.Background(), contract.TransportIPv6); !strings.Contains(warn, "Windows 防火墙") || !strings.Contains(warn, "专用、公用") || !strings.Contains(warn, "IPv4") {
		t.Fatalf("expected IPv6 firewall-off warning for EN output, got %q", warn)
	}
	if warn := winWarnGuard.CheckWarning(context.Background(), contract.TransportAuto); warn != "" {
		t.Fatalf("expected no warning in TransportAuto, got %q", warn)
	}

	winWarnCN := newTransportGuardForTest("windows", func(_ context.Context, _ string, _ string, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "show currentprofile state") {
			return []byte("专用配置文件设置:\n状态 关闭\n\n公用配置文件设置:\n状态 启用\n"), nil
		}
		return nil, nil
	}).(transportGuardWarningChecker)
	if warn := winWarnCN.CheckWarning(context.Background(), contract.TransportIPv4); !strings.Contains(warn, "专用") || strings.Contains(warn, "公用") || !strings.Contains(warn, "IPv6") {
		t.Fatalf("expected IPv4 firewall-off warning for ZH output, got %q", warn)
	}

	winOnGuard := newTransportGuardForTest("windows", func(_ context.Context, _ string, _ string, args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "show currentprofile state") {
			return []byte("Private Profile Settings:\nState ON\n\nPublic Profile Settings:\nState ON\n"), nil
		}
		return nil, nil
	}).(transportGuardWarningChecker)
	if warn := winOnGuard.CheckWarning(context.Background(), contract.TransportIPv6); warn != "" {
		t.Fatalf("expected no warning when firewall is ON, got %q", warn)
	}

	// 5. Verify AllocateEndpointListenPorts skips occupied UDP ports.
	occupied, err := net.ListenPacket("udp4", ":0")
	if err == nil {
		defer occupied.Close()
	}
	portMap, portSlice := AllocateEndpointListenPorts(orgs, nodes)
	if len(portSlice) != 1 || portMap["org-v6"] != portSlice[0] || portSlice[0] < DefaultTailscaleBasePort {
		t.Fatalf("unexpected allocated endpoint ports: map=%+v slice=%+v", portMap, portSlice)
	}
}

func TestGenerateSingBoxConfigMixedProxyModeAndValidation(t *testing.T) {
	orgs := []contract.Organization{
		{ID: "org-1", Name: "Studio", NodeHostname: "singtail-studio", StateDir: "data/ts-state-org-1"},
	}
	nodes := []contract.ExitNode{
		{ID: "ts-1", OrgID: "org-1", TailscaleIP: "100.64.0.10", PublicIP: "198.51.100.10", Online: true, Healthy: true},
	}
	rules := []contract.Rule{
		{ID: "r-1", Type: contract.RuleDomainSuffix, Payload: "openai.com", Action: contract.ActionExit, Enabled: true},
		{ID: "r-final", Type: contract.RuleFinal, Payload: "默认兜底", Action: contract.ActionExit, Enabled: true},
	}
	providers := []contract.RuleProvider{
		{Tag: "geoip-cn", URL: "https://example.com/geoip-cn.srs"},
		{Tag: "geosite-cn", URL: "https://example.com/geosite-cn.srs"},
	}

	settings := contract.DefaultSystemSettings()
	settings.ProxyMode = contract.ProxyModeMixed
	settings.MixedPort = 18900
	settings.AutoSystemProxy = true

	raw, err := GenerateSingBoxConfigWithOptions(orgs, nodes, "ts-1", contract.ModeRule, rules, providers, settings, ConfigOptions{
		TargetGOOS: "windows",
	})
	if err != nil {
		t.Fatalf("GenerateSingBoxConfigWithOptions(mixed) failed: %v", err)
	}

	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid mixed config json: %v", err)
	}

	inbounds := parsed["inbounds"].([]any)
	if len(inbounds) != 1 {
		t.Fatalf("expected exactly 1 inbound (mixed-in only) in mixed mode, got %d: %+v", len(inbounds), inbounds)
	}
	mixed := inbounds[0].(map[string]any)
	if mixed["type"] != "mixed" || mixed["tag"] != "mixed-in" || mixed["listen"] != "127.0.0.1" || int(mixed["listen_port"].(float64)) != 18900 {
		t.Fatalf("unexpected mixed inbound: %+v", mixed)
	}

	endpoints := parsed["endpoints"].([]any)
	if len(endpoints) != 1 {
		t.Fatalf("expected 1 tailscale endpoint preserved in mixed mode, got %d", len(endpoints))
	}
	route := parsed["route"].(map[string]any)
	if route["find_process"] != true {
		t.Fatalf("expected route.find_process=true preserved in mixed mode")
	}

	// Verify custom mixed port also applies in TUN mode alongside tun-in.
	tunCustomPort := settings.Clone()
	tunCustomPort.ProxyMode = contract.ProxyModeTun
	rawTun, err := GenerateSingBoxConfigWithOptions(orgs, nodes, "ts-1", contract.ModeRule, rules, providers, tunCustomPort, ConfigOptions{
		TargetGOOS: "windows",
	})
	if err != nil {
		t.Fatalf("GenerateSingBoxConfigWithOptions(tun custom port) failed: %v", err)
	}
	var parsedTun map[string]any
	if err := json.Unmarshal(rawTun, &parsedTun); err != nil {
		t.Fatalf("invalid tun json: %v", err)
	}
	tunInbounds := parsedTun["inbounds"].([]any)
	if len(tunInbounds) != 2 {
		t.Fatalf("expected 2 inbounds in TUN mode, got %d", len(tunInbounds))
	}
	if int(tunInbounds[1].(map[string]any)["listen_port"].(float64)) != 18900 {
		t.Fatalf("expected TUN mode mixed-in to use custom MixedPort 18900, got %+v", tunInbounds[1])
	}

	// Validation rejects invalid proxyMode, out-of-range ports, reserved ports, and fallback self-loop.
	invalidCases := []struct {
		name   string
		mutate func(*contract.SystemSettings)
	}{
		{name: "bad_mode", mutate: func(s *contract.SystemSettings) { s.ProxyMode = "socks" }},
		{name: "port_too_low", mutate: func(s *contract.SystemSettings) { s.MixedPort = 80 }},
		{name: "port_too_high", mutate: func(s *contract.SystemSettings) { s.MixedPort = 70000 }},
		{name: "port_daemon_conflict", mutate: func(s *contract.SystemSettings) { s.MixedPort = 4189 }},
		{name: "port_clash_conflict", mutate: func(s *contract.SystemSettings) { s.MixedPort = 19090 }},
		{name: "fallback_loop", mutate: func(s *contract.SystemSettings) {
			s.MixedPort = 18900
			s.FallbackProxyEnabled = true
			s.FallbackProxyAddr = "127.0.0.1:18900"
		}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			s := contract.DefaultSystemSettings()
			tc.mutate(&s)
			if _, err := ValidateAndNormalizeSettings(s); err == nil {
				t.Fatalf("expected validation error for case %s, got nil", tc.name)
			}
		})
	}

	if got := MixedProxyAddr(18900); got != "127.0.0.1:18900" {
		t.Fatalf("MixedProxyAddr(18900) = %q, want 127.0.0.1:18900", got)
	}
	if got := MixedProxyAddr(0); got != DefaultMixedProxy {
		t.Fatalf("MixedProxyAddr(0) = %q, want %s", got, DefaultMixedProxy)
	}
}

func TestGenerateSingBoxConfigWithCFRelaysAndSingBoxCheck(t *testing.T) {
	relays := []contract.CFRelayNode{
		{
			ID:            "cf-tokyo",
			Name:          "东京 VLESS",
			Protocol:      contract.CFProtocolVLESS,
			Transport:     contract.CFTransportWS,
			ServerName:    "jp.example.com",
			Host:          "jp.example.com",
			Port:          443,
			Path:          "/ws-secret?ed=2560",
			UUID:          "11111111-2222-3333-4444-555555555555",
			Fingerprint:   "chrome",
			PreferredIPv4: "104.16.12.34",
			PreferredIPv6: "2606:4700::6810:1234",
			Enabled:       true,
		},
		{
			ID:            "cf-sg",
			Name:          "新加坡 Trojan",
			Protocol:      contract.CFProtocolTrojan,
			Transport:     contract.CFTransportHTTPUpgrade,
			ServerName:    "sg.example.com",
			Host:          "sg.example.com",
			Port:          443,
			Path:          "/hu",
			Password:      "secret-trojan-pass",
			Fingerprint:   "edge",
			PreferredIPv4: "cf.090227.xyz",
			Enabled:       true,
		},
	}

	// 1. Standalone CF relays with zero Tailscale orgs + IPv6 transport mode
	settings := contract.DefaultSystemSettings()
	settings.ExitTransport = contract.TransportIPv6
	raw, err := GenerateSingBoxConfigWithOptions(nil, nil, "cf-tokyo", contract.ModeRule, nil, nil, settings, ConfigOptions{
		TargetGOOS: "windows",
		CFRelays:   relays,
	})
	if err != nil {
		t.Fatalf("GenerateSingBoxConfigWithOptions(cf-relays) failed: %v", err)
	}

	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("unmarshal cf-relay config failed: %v", err)
	}

	outbounds := doc["outbounds"].([]any)
	selector := outbounds[0].(map[string]any)
	if selector["default"] != "cf-tokyo" {
		t.Fatalf("expected selector default cf-tokyo, got %v", selector["default"])
	}
	selMembers := selector["outbounds"].([]any)
	if !containsString(selMembers, "cf-tokyo") || !containsString(selMembers, "cf-sg") {
		t.Fatalf("expected cf-tokyo and cf-sg in selector outbounds, got %+v", selMembers)
	}

	var tokyoOut, sgOut map[string]any
	for _, item := range outbounds {
		m := item.(map[string]any)
		switch m["tag"] {
		case "cf-tokyo":
			tokyoOut = m
		case "cf-sg":
			sgOut = m
		}
	}
	if tokyoOut == nil || tokyoOut["server"] != "2606:4700::6810:1234" || tokyoOut["type"] != "vless" {
		t.Fatalf("expected cf-tokyo IPv6 preferred server, got %+v", tokyoOut)
	}
	tokyoTr := tokyoOut["transport"].(map[string]any)
	if tokyoTr["type"] != "ws" || tokyoTr["path"] != "/ws-secret" || int(tokyoTr["max_early_data"].(float64)) != 2560 {
		t.Fatalf("expected ws transport with extracted max_early_data=2560, got %+v", tokyoTr)
	}
	if sgOut == nil || sgOut["type"] != "trojan" || sgOut["server"] != "cf.090227.xyz" {
		t.Fatalf("expected cf-sg domain server, got %+v", sgOut)
	}
	sgDR := sgOut["domain_resolver"].(map[string]any)
	if sgDR["server"] != dnsCNTag || sgDR["strategy"] != "ipv6_only" {
		t.Fatalf("expected cf-sg domain_resolver ipv6_only, got %+v", sgDR)
	}
	sgTr := sgOut["transport"].(map[string]any)
	if sgTr["type"] != "httpupgrade" || sgTr["host"] != "sg.example.com" || sgTr["path"] != "/hu" {
		t.Fatalf("expected httpupgrade transport, got %+v", sgTr)
	}

	// Verify CF preferred IPs are excluded from TUN routes to prevent routing loops
	tunIn := doc["inbounds"].([]any)[0].(map[string]any)
	tunExcludes := tunIn["route_exclude_address"].([]any)
	if !containsString(tunExcludes, "104.16.12.34/32") || !containsString(tunExcludes, "2606:4700::6810:1234/128") {
		t.Fatalf("expected CF preferred IPs in TUN route_exclude_address, got %+v", tunExcludes)
	}

	// Verify real sing-box check passes when bundled binary exists locally
	candidates := []string{
		filepath.Join("..", "..", "dist", "SingTail-windows-amd64-portable-latest", "bin", "sing-box.exe"),
		filepath.Join("..", "..", "dist", "SingTail-windows-amd64-portable", "bin", "sing-box.exe"),
		FindSingBoxBinary(),
	}
	binPath := ""
	for _, c := range candidates {
		if c != "" && isExecutableFile(c) {
			binPath = c
			break
		}
	}
	if binPath != "" {
		tmpDir := t.TempDir()
		cfgPath := filepath.Join(tmpDir, "cf-check.json")
		if err := os.WriteFile(cfgPath, raw, 0o644); err != nil {
			t.Fatalf("write temp config: %v", err)
		}
		cmd := exec.Command(binPath, "check", "-D", tmpDir, "-c", cfgPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("real sing-box check failed for CF relay config: %v\noutput:\n%s\nconfig:\n%s", err, string(out), string(raw))
		}
	}
}
