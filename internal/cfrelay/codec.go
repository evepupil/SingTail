package cfrelay

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/singtail/singtail/internal/contract"
)

// ParseImportText parses one or more CF relay nodes from standard share URIs (vless://, trojan://,
// including base64-encoded bundles), Clash Verge / Mihomo YAML snippets, or sing-box JSON outbounds.
func ParseImportText(raw string) ([]contract.CFRelayNode, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("导入内容不能为空")
	}

	// 1. Try sing-box JSON (object, array, or full config containing outbounds)
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		if nodes, err := parseSingBoxJSON(trimmed); err == nil && len(nodes) > 0 {
			return nodes, nil
		}
	}

	// 2. Try standard share URI lines (vless:// / trojan://)
	if strings.Contains(trimmed, "vless://") || strings.Contains(trimmed, "trojan://") {
		nodes, err := parseShareURIs(trimmed)
		if err == nil && len(nodes) > 0 {
			return nodes, nil
		}
	}

	// 3. Try Base64-encoded subscription content containing vless:// / trojan:// lines
	if decoded, ok := tryDecodeBase64Subscription(trimmed); ok {
		if nodes, err := parseShareURIs(decoded); err == nil && len(nodes) > 0 {
			return nodes, nil
		}
	}

	// 4. Try Clash Verge / Mihomo YAML
	if nodes, err := parseClashYAML(trimmed); err == nil && len(nodes) > 0 {
		return nodes, nil
	} else if err != nil {
		return nil, err
	}

	return nil, errors.New("无法识别导入内容：请粘贴 vless:// / trojan:// 链接、Clash Verge YAML 节点或 sing-box JSON")
}

// ExportNodes serializes one or more CF relay nodes to Clash Verge YAML, standard share URIs, or sing-box JSON.
func ExportNodes(
	nodes []contract.CFRelayNode,
	format string,
	variant string,
	globalTransport contract.ExitTransportMode,
) (contract.ExportCFRelaysResponse, error) {
	if len(nodes) == 0 {
		return contract.ExportCFRelaysResponse{}, errors.New("暂无可导出的 CF 中转节点")
	}

	fmtNorm := strings.ToLower(strings.TrimSpace(format))
	if fmtNorm == "" {
		fmtNorm = "clash"
	}
	varNorm := strings.ToLower(strings.TrimSpace(variant))
	if varNorm == "" {
		varNorm = "active"
	}
	switch varNorm {
	case "active", "ipv4", "ipv6", "dual":
	default:
		return contract.ExportCFRelaysResponse{}, fmt.Errorf("不支持的导出地址版本 %q", variant)
	}

	type exportEntry struct {
		node     contract.CFRelayNode
		name     string
		server   string
		ipVer    string // "", "ipv4", "ipv6", "ipv4-prefer", "ipv6-prefer"
		strategy string
	}

	entries := make([]exportEntry, 0, len(nodes)*2)
	for _, n := range nodes {
		norm, err := ValidateAndNormalize(n)
		if err != nil {
			continue
		}
		switch varNorm {
		case "ipv4":
			resolved := ResolveTargetAddress(norm, contract.TransportIPv4)
			entries = append(entries, exportEntry{
				node:     norm,
				name:     norm.Name,
				server:   resolved.Server,
				ipVer:    "ipv4",
				strategy: "ipv4_only",
			})
		case "ipv6":
			resolved := ResolveTargetAddress(norm, contract.TransportIPv6)
			entries = append(entries, exportEntry{
				node:     norm,
				name:     norm.Name,
				server:   resolved.Server,
				ipVer:    "ipv6",
				strategy: "ipv6_only",
			})
		case "dual":
			r4 := ResolveTargetAddress(norm, contract.TransportIPv4)
			r6 := ResolveTargetAddress(norm, contract.TransportIPv6)
			entries = append(entries,
				exportEntry{
					node:     norm,
					name:     norm.Name + " [IPv4]",
					server:   r4.Server,
					ipVer:    "ipv4",
					strategy: "ipv4_only",
				},
				exportEntry{
					node:     norm,
					name:     norm.Name + " [IPv6]",
					server:   r6.Server,
					ipVer:    "ipv6",
					strategy: "ipv6_only",
				},
			)
		default: // active
			resolved := ResolveTargetAddress(norm, globalTransport)
			ipVer := ""
			if resolved.Family == "ipv4" {
				ipVer = "ipv4-prefer"
			} else if resolved.Family == "ipv6" {
				ipVer = "ipv6-prefer"
			}
			entries = append(entries, exportEntry{
				node:     norm,
				name:     norm.Name,
				server:   resolved.Server,
				ipVer:    ipVer,
				strategy: resolved.ResolverStrategy,
			})
		}
	}

	if len(entries) == 0 {
		return contract.ExportCFRelaysResponse{}, errors.New("没有有效的 CF 中转节点可导出")
	}

	switch fmtNorm {
	case "clash":
		var b strings.Builder
		b.WriteString("proxies:\n")
		for _, e := range entries {
			writeClashProxyYAML(&b, e.node, e.name, e.server, e.ipVer)
		}
		return contract.ExportCFRelaysResponse{
			Format:   "clash",
			Variant:  varNorm,
			Filename: "singtail-cf-clash.yaml",
			Content:  b.String(),
			Count:    len(entries),
		}, nil

	case "uri":
		lines := make([]string, 0, len(entries))
		for _, e := range entries {
			lines = append(lines, buildShareURI(e.node, e.name, e.server))
		}
		return contract.ExportCFRelaysResponse{
			Format:   "uri",
			Variant:  varNorm,
			Filename: "singtail-cf-links.txt",
			Content:  strings.Join(lines, "\n") + "\n",
			Count:    len(entries),
		}, nil

	case "singbox":
		outbounds := make([]map[string]any, 0, len(entries))
		for _, e := range entries {
			outbounds = append(outbounds, BuildSingBoxOutboundMap(e.node, e.name, e.server, e.strategy, "dns-cn"))
		}
		var payload any = map[string]any{"outbounds": outbounds}
		if len(outbounds) == 1 {
			payload = outbounds[0]
		}
		rawBytes, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			return contract.ExportCFRelaysResponse{}, err
		}
		return contract.ExportCFRelaysResponse{
			Format:   "singbox",
			Variant:  varNorm,
			Filename: "singtail-cf-singbox.json",
			Content:  string(rawBytes) + "\n",
			Count:    len(entries),
		}, nil

	default:
		return contract.ExportCFRelaysResponse{}, fmt.Errorf("不支持的导出格式 %q（支持 clash / uri / singbox）", format)
	}
}

// BuildSingBoxOutboundMap builds a sing-box 1.14+ compliant vless/trojan outbound map.
func BuildSingBoxOutboundMap(n contract.CFRelayNode, tag, server, resolverStrategy, dnsServerTag string) map[string]any {
	host := n.Host
	if host == "" {
		host = n.ServerName
	}

	tlsCfg := map[string]any{
		"enabled":     true,
		"server_name": n.ServerName,
	}
	if n.Insecure {
		tlsCfg["insecure"] = true
	}
	if len(n.ALPN) > 0 {
		tlsCfg["alpn"] = n.ALPN
	}
	if n.Fingerprint != "" && n.Fingerprint != "none" {
		tlsCfg["utls"] = map[string]any{
			"enabled":     true,
			"fingerprint": n.Fingerprint,
		}
	}

	var transportCfg map[string]any
	if n.Transport == contract.CFTransportHTTPUpgrade {
		cleanPath, _ := SplitWSEarlyData(n.Path)
		transportCfg = map[string]any{
			"type": "httpupgrade",
			"host": host,
			"path": cleanPath,
		}
	} else {
		cleanPath, maxED := SplitWSEarlyData(n.Path)
		transportCfg = map[string]any{
			"type": "ws",
			"path": cleanPath,
			"headers": map[string]any{
				"Host": host,
			},
		}
		if maxED > 0 {
			transportCfg["max_early_data"] = maxED
			transportCfg["early_data_header_name"] = "Sec-WebSocket-Protocol"
		}
	}

	out := map[string]any{
		"type":        string(n.Protocol),
		"tag":         tag,
		"server":      server,
		"server_port": n.Port,
		"tls":         tlsCfg,
		"transport":   transportCfg,
	}
	if n.Protocol == contract.CFProtocolVLESS {
		out["uuid"] = n.UUID
	} else {
		out["password"] = n.Password
	}

	if net.ParseIP(server) == nil && strings.TrimSpace(dnsServerTag) != "" {
		if resolverStrategy != "" {
			out["domain_resolver"] = map[string]any{
				"server":   dnsServerTag,
				"strategy": resolverStrategy,
			}
		} else {
			out["domain_resolver"] = dnsServerTag
		}
	}

	return out
}

func writeClashProxyYAML(b *strings.Builder, n contract.CFRelayNode, name, server, ipVersion string) {
	host := n.Host
	if host == "" {
		host = n.ServerName
	}

	fmt.Fprintf(b, "  - name: %s\n", yamlQuote(name))
	fmt.Fprintf(b, "    type: %s\n", n.Protocol)
	fmt.Fprintf(b, "    server: %s\n", yamlQuote(server))
	fmt.Fprintf(b, "    port: %d\n", n.Port)
	if n.Protocol == contract.CFProtocolVLESS {
		fmt.Fprintf(b, "    uuid: %s\n", yamlQuote(n.UUID))
		fmt.Fprintf(b, "    tls: true\n")
		fmt.Fprintf(b, "    servername: %s\n", yamlQuote(n.ServerName))
	} else {
		fmt.Fprintf(b, "    password: %s\n", yamlQuote(n.Password))
		fmt.Fprintf(b, "    sni: %s\n", yamlQuote(n.ServerName))
	}
	fmt.Fprintf(b, "    udp: true\n")
	fmt.Fprintf(b, "    skip-cert-verify: %t\n", n.Insecure)
	if n.Fingerprint != "" && n.Fingerprint != "none" {
		fmt.Fprintf(b, "    client-fingerprint: %s\n", n.Fingerprint)
	}
	if ipVersion != "" {
		fmt.Fprintf(b, "    ip-version: %s\n", ipVersion)
	}
	if len(n.ALPN) > 0 {
		fmt.Fprintf(b, "    alpn:\n")
		for _, a := range n.ALPN {
			fmt.Fprintf(b, "      - %s\n", yamlQuote(a))
		}
	}
	// Both WebSocket and HTTPUpgrade use network: ws in Clash Verge / Mihomo.
	fmt.Fprintf(b, "    network: ws\n")
	fmt.Fprintf(b, "    ws-opts:\n")
	fmt.Fprintf(b, "      path: %s\n", yamlQuote(n.Path))
	fmt.Fprintf(b, "      headers:\n")
	fmt.Fprintf(b, "        Host: %s\n", yamlQuote(host))
	if n.Transport == contract.CFTransportHTTPUpgrade {
		fmt.Fprintf(b, "      v2ray-http-upgrade: true\n")
		fmt.Fprintf(b, "      v2ray-http-upgrade-fast-open: true\n")
	}
}

func buildShareURI(n contract.CFRelayNode, name, server string) string {
	host := n.Host
	if host == "" {
		host = n.ServerName
	}

	q := url.Values{}
	if n.Protocol == contract.CFProtocolVLESS {
		q.Set("encryption", "none")
	}
	q.Set("security", "tls")
	q.Set("type", string(n.Transport))
	q.Set("sni", n.ServerName)
	q.Set("host", host)
	q.Set("path", n.Path)
	if n.Fingerprint != "" && n.Fingerprint != "none" {
		q.Set("fp", n.Fingerprint)
	}
	if n.Insecure {
		q.Set("allowInsecure", "1")
	}
	if len(n.ALPN) > 0 {
		q.Set("alpn", strings.Join(n.ALPN, ","))
	}

	cred := n.UUID
	if n.Protocol == contract.CFProtocolTrojan {
		cred = n.Password
	}
	u := url.URL{
		Scheme:   string(n.Protocol),
		User:     url.User(cred),
		Host:     net.JoinHostPort(server, strconv.Itoa(n.Port)),
		RawQuery: q.Encode(),
		Fragment: name,
	}
	return u.String()
}

func yamlQuote(s string) string {
	escaped := strings.ReplaceAll(s, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	return `"` + escaped + `"`
}

func parseShareURIs(raw string) ([]contract.CFRelayNode, error) {
	lines := strings.FieldsFunc(raw, func(r rune) bool {
		return r == '\n' || r == '\r'
	})
	nodes := make([]contract.CFRelayNode, 0, len(lines))
	var firstErr error
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		lower := strings.ToLower(trimmed)
		if !strings.HasPrefix(lower, "vless://") && !strings.HasPrefix(lower, "trojan://") {
			continue
		}
		node, err := parseSingleShareURI(trimmed)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		nodes = append(nodes, node)
	}
	if len(nodes) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return nodes, nil
}

func parseSingleShareURI(raw string) (contract.CFRelayNode, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return contract.CFRelayNode{}, fmt.Errorf("分享链接格式无效: %w", err)
	}
	scheme := strings.ToLower(strings.TrimSpace(parsed.Scheme))
	var proto contract.CFProtocol
	switch scheme {
	case "vless":
		proto = contract.CFProtocolVLESS
	case "trojan":
		proto = contract.CFProtocolTrojan
	default:
		return contract.CFRelayNode{}, fmt.Errorf("暂不支持协议 %q（仅支持 vless / trojan）", scheme)
	}

	cred := ""
	if parsed.User != nil {
		cred = parsed.User.Username()
		if pw, hasPw := parsed.User.Password(); hasPw && pw != "" {
			cred = cred + ":" + pw
		}
	}
	if decodedCred, err := url.QueryUnescape(cred); err == nil {
		cred = decodedCred
	}

	server := CleanEndpointLiteral(parsed.Hostname())
	port := DefaultPort
	if pStr := strings.TrimSpace(parsed.Port()); pStr != "" {
		if p, convErr := strconv.Atoi(pStr); convErr == nil && p > 0 && p <= 65535 {
			port = p
		}
	}

	q := parsed.Query()
	transportStr := strings.ToLower(strings.TrimSpace(firstNonEmpty(q.Get("type"), q.Get("net"), "ws")))
	transport := contract.CFTransportWS
	if transportStr == "httpupgrade" {
		transport = contract.CFTransportHTTPUpgrade
	}

	sni := cleanHostname(firstNonEmpty(q.Get("sni"), q.Get("peer"), q.Get("servername")))
	host := cleanHostname(firstNonEmpty(q.Get("host"), sni))
	if sni == "" {
		sni = host
	}
	if sni == "" && net.ParseIP(server) == nil {
		sni = cleanHostname(server)
	}
	if host == "" {
		host = sni
	}

	wsPath := strings.TrimSpace(q.Get("path"))
	if wsPath == "" {
		wsPath = DefaultPath
	}
	if ed := strings.TrimSpace(q.Get("ed")); ed != "" && !strings.Contains(wsPath, "ed=") {
		if strings.Contains(wsPath, "?") {
			wsPath += "&ed=" + ed
		} else {
			wsPath += "?ed=" + ed
		}
	}

	fp := strings.ToLower(strings.TrimSpace(firstNonEmpty(q.Get("fp"), q.Get("fingerprint"), DefaultFingerprint)))
	insecure := isTruthyString(firstNonEmpty(q.Get("allowInsecure"), q.Get("insecure"), q.Get("skip-cert-verify")))
	var alpn []string
	if rawALPN := strings.TrimSpace(q.Get("alpn")); rawALPN != "" {
		for _, part := range strings.Split(rawALPN, ",") {
			if t := strings.TrimSpace(part); t != "" {
				alpn = append(alpn, t)
			}
		}
	}

	name := strings.TrimSpace(parsed.Fragment)
	if decodedName, err := url.QueryUnescape(name); err == nil && strings.TrimSpace(decodedName) != "" {
		name = strings.TrimSpace(decodedName)
	}
	if name == "" {
		name = sni
	}

	node := contract.CFRelayNode{
		Name:        name,
		Protocol:    proto,
		Transport:   transport,
		ServerName:  sni,
		Host:        host,
		Port:        port,
		Path:        wsPath,
		Fingerprint: fp,
		Insecure:    insecure,
		ALPN:        alpn,
		Enabled:     true,
	}
	if proto == contract.CFProtocolVLESS {
		node.UUID = cred
	} else {
		node.Password = cred
	}

	assignServerEndpoint(&node, server, "")
	return ValidateAndNormalize(node)
}

func assignServerEndpoint(node *contract.CFRelayNode, server, ipVersion string) {
	cleaned, kind := ClassifyEndpoint(server)
	if cleaned == "" {
		return
	}
	switch kind {
	case "ipv4":
		node.PreferredIPv4 = cleaned
	case "ipv6":
		node.PreferredIPv6 = cleaned
		if node.PreferredStack == "" {
			node.PreferredStack = contract.CFStackIPv6
		}
	case "domain":
		if !strings.EqualFold(cleaned, node.ServerName) {
			if strings.Contains(strings.ToLower(ipVersion), "ipv6") {
				node.PreferredIPv6 = cleaned
				node.PreferredStack = contract.CFStackIPv6
			} else {
				node.PreferredIPv4 = cleaned
			}
		}
	}
	switch strings.ToLower(strings.TrimSpace(ipVersion)) {
	case "ipv6", "ipv6-prefer":
		node.PreferredStack = contract.CFStackIPv6
	case "ipv4", "ipv4-prefer":
		node.PreferredStack = contract.CFStackIPv4
	}
}

func tryDecodeBase64Subscription(raw string) (string, bool) {
	compact := strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, raw)
	if len(compact) < 24 || strings.ContainsAny(compact, ":{}") {
		return "", false
	}
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if b, err := enc.DecodeString(compact); err == nil {
			s := string(b)
			if strings.Contains(s, "vless://") || strings.Contains(s, "trojan://") {
				return s, true
			}
		}
	}
	return "", false
}

func parseSingBoxJSON(raw string) ([]contract.CFRelayNode, error) {
	var rawObjects []map[string]any
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "[") {
		if err := json.Unmarshal([]byte(trimmed), &rawObjects); err != nil {
			return nil, err
		}
	} else {
		var single map[string]any
		if err := json.Unmarshal([]byte(trimmed), &single); err != nil {
			return nil, err
		}
		if obs, ok := single["outbounds"].([]any); ok {
			for _, item := range obs {
				if m, ok := item.(map[string]any); ok {
					rawObjects = append(rawObjects, m)
				}
			}
		} else {
			rawObjects = append(rawObjects, single)
		}
	}

	nodes := make([]contract.CFRelayNode, 0, len(rawObjects))
	for _, m := range rawObjects {
		typ := strings.ToLower(strings.TrimSpace(asString(m["type"])))
		if typ != "vless" && typ != "trojan" {
			continue
		}
		proto := contract.CFProtocol(typ)
		server := CleanEndpointLiteral(asString(m["server"]))
		port := asInt(m["server_port"], DefaultPort)

		tlsMap, _ := m["tls"].(map[string]any)
		sni := cleanHostname(asString(tlsMap["server_name"]))
		insecure := asBool(tlsMap["insecure"])
		var alpn []string
		if rawALPN, ok := tlsMap["alpn"].([]any); ok {
			for _, a := range rawALPN {
				if s := strings.TrimSpace(asString(a)); s != "" {
					alpn = append(alpn, s)
				}
			}
		}
		fp := DefaultFingerprint
		if utlsMap, ok := tlsMap["utls"].(map[string]any); ok {
			if f := strings.TrimSpace(asString(utlsMap["fingerprint"])); f != "" {
				fp = f
			}
		}

		trMap, _ := m["transport"].(map[string]any)
		trType := strings.ToLower(strings.TrimSpace(asString(trMap["type"])))
		transport := contract.CFTransportWS
		if trType == "httpupgrade" {
			transport = contract.CFTransportHTTPUpgrade
		}
		wsPath := strings.TrimSpace(asString(trMap["path"]))
		if wsPath == "" {
			wsPath = DefaultPath
		}
		if maxED := asInt(trMap["max_early_data"], 0); maxED > 0 && !strings.Contains(wsPath, "ed=") {
			if strings.Contains(wsPath, "?") {
				wsPath += fmt.Sprintf("&ed=%d", maxED)
			} else {
				wsPath += fmt.Sprintf("?ed=%d", maxED)
			}
		}
		host := cleanHostname(asString(trMap["host"]))
		if headers, ok := trMap["headers"].(map[string]any); ok {
			for hk, hv := range headers {
				if strings.EqualFold(hk, "Host") {
					host = cleanHostname(asString(hv))
				}
			}
		}
		if sni == "" {
			sni = host
		}
		if sni == "" && net.ParseIP(server) == nil {
			sni = cleanHostname(server)
		}
		if host == "" {
			host = sni
		}

		ipVer := ""
		if dr, ok := m["domain_resolver"].(map[string]any); ok {
			st := strings.ToLower(strings.TrimSpace(asString(dr["strategy"])))
			if strings.Contains(st, "ipv6") {
				ipVer = "ipv6"
			} else if strings.Contains(st, "ipv4") {
				ipVer = "ipv4"
			}
		}

		node := contract.CFRelayNode{
			Name:        firstNonEmpty(strings.TrimSpace(asString(m["tag"])), sni),
			Protocol:    proto,
			Transport:   transport,
			ServerName:  sni,
			Host:        host,
			Port:        port,
			Path:        wsPath,
			UUID:        strings.TrimSpace(asString(m["uuid"])),
			Password:    strings.TrimSpace(asString(m["password"])),
			Fingerprint: fp,
			Insecure:    insecure,
			ALPN:        alpn,
			Enabled:     true,
		}
		assignServerEndpoint(&node, server, ipVer)
		norm, err := ValidateAndNormalize(node)
		if err != nil {
			continue
		}
		nodes = append(nodes, norm)
	}
	if len(nodes) == 0 {
		return nil, errors.New("JSON 中未找到有效的 VLESS / Trojan 节点")
	}
	return nodes, nil
}

// parseClashYAML extracts VLESS / Trojan nodes from Clash Verge / Mihomo YAML blocks or inline maps.
func parseClashYAML(raw string) ([]contract.CFRelayNode, error) {
	items := extractClashProxyMaps(raw)
	if len(items) == 0 {
		return nil, nil
	}

	nodes := make([]contract.CFRelayNode, 0, len(items))
	var firstErr error
	for _, item := range items {
		typ := strings.ToLower(strings.TrimSpace(item["type"]))
		if typ != "vless" && typ != "trojan" {
			continue
		}
		proto := contract.CFProtocol(typ)
		server := CleanEndpointLiteral(item["server"])
		port := DefaultPort
		if p, err := strconv.Atoi(strings.TrimSpace(item["port"])); err == nil && p > 0 && p <= 65535 {
			port = p
		}

		sni := cleanHostname(firstNonEmpty(item["servername"], item["sni"]))
		host := cleanHostname(firstNonEmpty(item["ws-opts.headers.host"], item["ws-headers.host"], sni))
		if sni == "" {
			sni = host
		}
		if sni == "" && net.ParseIP(server) == nil {
			sni = cleanHostname(server)
		}
		if host == "" {
			host = sni
		}

		network := strings.ToLower(strings.TrimSpace(item["network"]))
		transport := contract.CFTransportWS
		if network == "httpupgrade" || isTruthyString(item["ws-opts.v2ray-http-upgrade"]) {
			transport = contract.CFTransportHTTPUpgrade
		}

		wsPath := strings.TrimSpace(firstNonEmpty(item["ws-opts.path"], item["ws-path"], DefaultPath))
		if maxED, err := strconv.Atoi(strings.TrimSpace(item["ws-opts.max-early-data"])); err == nil && maxED > 0 && !strings.Contains(wsPath, "ed=") {
			if strings.Contains(wsPath, "?") {
				wsPath += fmt.Sprintf("&ed=%d", maxED)
			} else {
				wsPath += fmt.Sprintf("?ed=%d", maxED)
			}
		}

		fp := strings.ToLower(strings.TrimSpace(firstNonEmpty(item["client-fingerprint"], item["fingerprint"], DefaultFingerprint)))
		insecure := isTruthyString(item["skip-cert-verify"])

		var alpn []string
		if rawALPN := strings.TrimSpace(item["alpn"]); rawALPN != "" {
			for _, part := range strings.Split(rawALPN, ",") {
				if t := strings.TrimSpace(part); t != "" {
					alpn = append(alpn, t)
				}
			}
		}

		node := contract.CFRelayNode{
			Name:        firstNonEmpty(strings.TrimSpace(item["name"]), sni),
			Protocol:    proto,
			Transport:   transport,
			ServerName:  sni,
			Host:        host,
			Port:        port,
			Path:        wsPath,
			UUID:        strings.TrimSpace(item["uuid"]),
			Password:    strings.TrimSpace(item["password"]),
			Fingerprint: fp,
			Insecure:    insecure,
			ALPN:        alpn,
			Enabled:     true,
		}
		assignServerEndpoint(&node, server, item["ip-version"])
		norm, err := ValidateAndNormalize(node)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		nodes = append(nodes, norm)
	}
	if len(nodes) == 0 && firstErr != nil {
		return nil, firstErr
	}
	return nodes, nil
}

// extractClashProxyMaps parses both block-style YAML proxy entries and flow-style `- { ... }` entries.
func extractClashProxyMaps(raw string) []map[string]string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var results []map[string]string

	inProxiesSection := false
	hasProxiesHeader := false
	for _, l := range lines {
		t := strings.TrimSpace(stripYAMLComment(l))
		if t == "proxies:" {
			hasProxiesHeader = true
			break
		}
	}
	if !hasProxiesHeader {
		inProxiesSection = true
	}

	var current map[string]string
	itemIndent := -1
	type indentCtx struct {
		indent int
		prefix string
	}
	var stack []indentCtx
	inALPNList := false
	alpnIndent := -1

	flushCurrent := func() {
		if current != nil && len(current) > 0 {
			results = append(results, current)
		}
		current = nil
		stack = nil
		inALPNList = false
		alpnIndent = -1
	}

	for _, rawLine := range lines {
		cleanLine := stripYAMLComment(rawLine)
		trimmed := strings.TrimSpace(cleanLine)
		if trimmed == "" || trimmed == "---" {
			continue
		}
		indent := countLeadingSpaces(cleanLine)

		// Detect top-level section switches when inside a full Clash config
		if hasProxiesHeader && indent == 0 && !strings.HasPrefix(trimmed, "-") {
			if trimmed == "proxies:" {
				inProxiesSection = true
				continue
			}
			if strings.HasSuffix(trimmed, ":") {
				if inProxiesSection {
					flushCurrent()
					inProxiesSection = false
				}
				continue
			}
		}
		if !inProxiesSection {
			continue
		}

		// Handle `- { ... }` flow-style single-line proxy object
		if strings.HasPrefix(trimmed, "- {") || strings.HasPrefix(trimmed, "{") {
			flushCurrent()
			flowBody := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
			if m := parseYAMLFlowObject(flowBody); len(m) > 0 {
				results = append(results, m)
			}
			continue
		}

		// Handle ALPN sequence items (`- h2`, `- http/1.1`)
		if inALPNList && strings.HasPrefix(trimmed, "- ") && indent >= alpnIndent {
			val := unquoteYAML(strings.TrimSpace(strings.TrimPrefix(trimmed, "-")))
			if val != "" && current != nil {
				if prev := current["alpn"]; prev != "" {
					current["alpn"] = prev + "," + val
				} else {
					current["alpn"] = val
				}
			}
			continue
		}
		inALPNList = false

		// Start of a new list item `- key: val`
		if strings.HasPrefix(trimmed, "- ") && (itemIndent < 0 || indent <= itemIndent) {
			flushCurrent()
			itemIndent = indent
			current = make(map[string]string)
			rest := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
			if k, v, ok := splitYAMLKV(rest); ok {
				current[strings.ToLower(k)] = unquoteYAML(v)
			}
			continue
		}

		// Single proxy object without leading `- `
		if current == nil && strings.Contains(trimmed, ":") {
			current = make(map[string]string)
			itemIndent = indent
		}
		if current == nil {
			continue
		}

		// Pop stack entries deeper or equal to current indent
		for len(stack) > 0 && indent <= stack[len(stack)-1].indent {
			stack = stack[:len(stack)-1]
		}

		k, v, ok := splitYAMLKV(trimmed)
		if !ok {
			continue
		}
		keyLower := strings.ToLower(k)
		fullKey := keyLower
		if len(stack) > 0 {
			fullKey = stack[len(stack)-1].prefix + "." + keyLower
		}

		vTrim := strings.TrimSpace(v)
		if vTrim == "" {
			if fullKey == "alpn" {
				inALPNList = true
				alpnIndent = indent
			} else {
				stack = append(stack, indentCtx{indent: indent, prefix: fullKey})
			}
			continue
		}
		if strings.HasPrefix(vTrim, "{") && strings.HasSuffix(vTrim, "}") {
			nested := parseYAMLFlowObject(vTrim)
			for nk, nv := range nested {
				current[fullKey+"."+nk] = nv
			}
			continue
		}
		if fullKey == "alpn" && strings.HasPrefix(vTrim, "[") && strings.HasSuffix(vTrim, "]") {
			inner := strings.TrimSuffix(strings.TrimPrefix(vTrim, "["), "]")
			parts := strings.Split(inner, ",")
			cleanParts := make([]string, 0, len(parts))
			for _, p := range parts {
				if u := unquoteYAML(p); u != "" {
					cleanParts = append(cleanParts, u)
				}
			}
			current["alpn"] = strings.Join(cleanParts, ",")
			continue
		}
		current[fullKey] = unquoteYAML(vTrim)
	}
	flushCurrent()
	return results
}

func parseYAMLFlowObject(raw string) map[string]string {
	s := strings.TrimSpace(raw)
	if !strings.HasPrefix(s, "{") || !strings.HasSuffix(s, "}") {
		return nil
	}
	inner := strings.TrimSpace(s[1 : len(s)-1])
	out := make(map[string]string)
	for _, token := range splitTopLevel(inner, ',') {
		k, v, ok := splitYAMLKV(strings.TrimSpace(token))
		if !ok {
			continue
		}
		keyLower := strings.ToLower(unquoteYAML(k))
		vTrim := strings.TrimSpace(v)
		if strings.HasPrefix(vTrim, "{") && strings.HasSuffix(vTrim, "}") {
			for nk, nv := range parseYAMLFlowObject(vTrim) {
				out[keyLower+"."+nk] = nv
			}
		} else if strings.HasPrefix(vTrim, "[") && strings.HasSuffix(vTrim, "]") {
			listInner := strings.TrimSuffix(strings.TrimPrefix(vTrim, "["), "]")
			parts := make([]string, 0)
			for _, p := range splitTopLevel(listInner, ',') {
				if u := unquoteYAML(p); u != "" {
					parts = append(parts, u)
				}
			}
			out[keyLower] = strings.Join(parts, ",")
		} else {
			out[keyLower] = unquoteYAML(vTrim)
		}
	}
	return out
}

func splitTopLevel(s string, sep rune) []string {
	var parts []string
	var cur strings.Builder
	depthBrace := 0
	depthBracket := 0
	inSingle := false
	inDouble := false
	escaped := false

	for _, r := range s {
		if escaped {
			cur.WriteRune(r)
			escaped = false
			continue
		}
		if r == '\\' && inDouble {
			cur.WriteRune(r)
			escaped = true
			continue
		}
		switch r {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '{':
			if !inSingle && !inDouble {
				depthBrace++
			}
		case '}':
			if !inSingle && !inDouble && depthBrace > 0 {
				depthBrace--
			}
		case '[':
			if !inSingle && !inDouble {
				depthBracket++
			}
		case ']':
			if !inSingle && !inDouble && depthBracket > 0 {
				depthBracket--
			}
		}
		if r == sep && !inSingle && !inDouble && depthBrace == 0 && depthBracket == 0 {
			parts = append(parts, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteRune(r)
	}
	if cur.Len() > 0 {
		parts = append(parts, cur.String())
	}
	return parts
}

func splitYAMLKV(line string) (key, val string, ok bool) {
	inSingle := false
	inDouble := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == '\'' && !inDouble {
			inSingle = !inSingle
		} else if c == '"' && !inSingle {
			inDouble = !inDouble
		} else if c == ':' && !inSingle && !inDouble {
			if i+1 == len(line) || line[i+1] == ' ' || line[i+1] == '\t' {
				return strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:]), true
			}
		}
	}
	return "", "", false
}

func stripYAMLComment(line string) string {
	inSingle := false
	inDouble := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if c == '\'' && !inDouble {
			inSingle = !inSingle
		} else if c == '"' && !inSingle {
			inDouble = !inDouble
		} else if c == '#' && !inSingle && !inDouble {
			if i == 0 || line[i-1] == ' ' || line[i-1] == '\t' {
				return line[:i]
			}
		}
	}
	return line
}

func unquoteYAML(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 {
		if s[0] == '"' && s[len(s)-1] == '"' {
			if unq, err := strconv.Unquote(s); err == nil {
				return unq
			}
			return s[1 : len(s)-1]
		}
		if s[0] == '\'' && s[len(s)-1] == '\'' {
			return strings.ReplaceAll(s[1:len(s)-1], "''", "'")
		}
	}
	return s
}

func countLeadingSpaces(s string) int {
	n := 0
	for _, r := range s {
		if r == ' ' {
			n++
		} else if r == '\t' {
			n += 2
		} else {
			break
		}
	}
	return n
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func isTruthyString(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func asString(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case float64:
		return strconv.FormatFloat(val, 'f', -1, 64)
	case int:
		return strconv.Itoa(val)
	default:
		return ""
	}
}

func asInt(v any, fallback int) int {
	switch val := v.(type) {
	case float64:
		return int(val)
	case int:
		return val
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(val)); err == nil {
			return n
		}
	}
	return fallback
}

func asBool(v any) bool {
	switch val := v.(type) {
	case bool:
		return val
	case string:
		return isTruthyString(val)
	default:
		return false
	}
}
