package cfrelay

import (
	"context"
	"encoding/base64"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/singtail/singtail/internal/contract"
)

func sampleVLESSNode() contract.CFRelayNode {
	return contract.CFRelayNode{
		Name:          "东京 CF 中转",
		Protocol:      contract.CFProtocolVLESS,
		Transport:     contract.CFTransportWS,
		ServerName:    "jp.example.com",
		Host:          "jp.example.com",
		Port:          443,
		Path:          "/ws-tunnel?ed=2560",
		UUID:          "11111111-2222-3333-4444-555555555555",
		Fingerprint:   "chrome",
		PreferredIPv4: "104.16.12.34",
		PreferredIPv6: "2606:4700::6810:1234",
		Enabled:       true,
	}
}

func sampleTrojanHTTPUpgradeNode() contract.CFRelayNode {
	return contract.CFRelayNode{
		Name:          "新加坡 Trojan",
		Protocol:      contract.CFProtocolTrojan,
		Transport:     contract.CFTransportHTTPUpgrade,
		ServerName:    "sg.example.com",
		Host:          "sg.example.com",
		Port:          443,
		Path:          "/hu-stream",
		Password:      "s3cr3t-pass!",
		Fingerprint:   "edge",
		PreferredIPv4: "cf.090227.xyz",
		Enabled:       true,
	}
}

func TestManagerCRUDAndValidation(t *testing.T) {
	mgr := NewManager(nil)

	// Reject IPv6 placed in IPv4 preferred field
	bad := sampleVLESSNode()
	bad.PreferredIPv4 = "2606:4700::1"
	if _, err := mgr.Upsert(bad); err == nil {
		t.Fatalf("expected error when IPv6 address is put in PreferredIPv4")
	}

	// Reject IPv4 placed in IPv6 preferred field
	bad2 := sampleVLESSNode()
	bad2.PreferredIPv6 = "104.16.1.1"
	if _, err := mgr.Upsert(bad2); err == nil {
		t.Fatalf("expected error when IPv4 address is put in PreferredIPv6")
	}

	created, err := mgr.Upsert(sampleVLESSNode())
	if err != nil {
		t.Fatalf("Upsert valid node failed: %v", err)
	}
	if !strings.HasPrefix(created.ID, OutboundTagPrefix) {
		t.Fatalf("expected cf- prefixed ID, got %q", created.ID)
	}

	// Apply optimization result and confirm persistence
	bestV4 := &contract.CFOptimizeCandidate{Address: "172.64.55.66", Family: "ipv4", LatencyMs: 42, SpeedMBps: 28.5, Colo: "HKG"}
	bestV6 := &contract.CFOptimizeCandidate{Address: "2606:4700::99", Family: "ipv6", LatencyMs: 38, SpeedMBps: 31.2, Colo: "NRT"}
	updated, err := mgr.ApplyOptimizedResult(created.ID, bestV4, bestV6, "Cloudflare 官方段", time.Date(2026, 12, 29, 17, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ApplyOptimizedResult failed: %v", err)
	}
	if updated.PreferredIPv4 != "172.64.55.66" || updated.PreferredIPv6 != "2606:4700::99" || updated.Colo != "HKG" {
		t.Fatalf("unexpected optimized node state: %+v", updated)
	}

	// Update metadata without losing telemetry
	edited := updated
	edited.Name = "东京主力"
	edited.LatencyMs = 0
	edited.Colo = ""
	saved, err := mgr.Upsert(edited)
	if err != nil {
		t.Fatalf("Upsert edit failed: %v", err)
	}
	if saved.Name != "东京主力" || saved.LatencyMs != 42 || saved.Colo != "HKG" {
		t.Fatalf("expected telemetry preserved on edit, got %+v", saved)
	}

	exitNodes := mgr.ListExitNodes(contract.TransportIPv6)
	if len(exitNodes) != 1 || exitNodes[0].Source != contract.ExitSourceCFRelay || exitNodes[0].Endpoint != "2606:4700::99" || !exitNodes[0].IPv6Capable {
		t.Fatalf("unexpected projected exit node: %+v", exitNodes)
	}

	if err := mgr.Delete(created.ID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if len(mgr.List()) != 0 {
		t.Fatalf("expected empty list after delete")
	}
}

func TestResolveTargetAddressDualStack(t *testing.T) {
	node := sampleVLESSNode()

	rAuto := ResolveTargetAddress(node, contract.TransportAuto)
	if rAuto.Server != "104.16.12.34" || !rAuto.IPv6Capable || rAuto.StackLabel != "CF · 双栈优选" {
		t.Fatalf("unexpected auto resolution: %+v", rAuto)
	}

	rV6 := ResolveTargetAddress(node, contract.TransportIPv6)
	if rV6.Server != "2606:4700::6810:1234" || rV6.Family != "ipv6" || rV6.StackLabel != "CF · IPv6 优选" {
		t.Fatalf("unexpected ipv6 resolution: %+v", rV6)
	}

	rV4 := ResolveTargetAddress(node, contract.TransportIPv4)
	if rV4.Server != "104.16.12.34" || rV4.Family != "ipv4" || rV4.StackLabel != "CF · IPv4 优选" {
		t.Fatalf("unexpected ipv4 resolution: %+v", rV4)
	}

	// Domain preferred endpoint switches DNS strategy cleanly under single-stack modes
	domNode := sampleTrojanHTTPUpgradeNode()
	domV6 := ResolveTargetAddress(domNode, contract.TransportIPv6)
	if domV6.Server != "cf.090227.xyz" || !domV6.IsDomain || domV6.ResolverStrategy != "ipv6_only" {
		t.Fatalf("unexpected domain ipv6 resolution: %+v", domV6)
	}
	domV4 := ResolveTargetAddress(domNode, contract.TransportIPv4)
	if domV4.Server != "cf.090227.xyz" || !domV4.IsDomain || domV4.ResolverStrategy != "ipv4_only" {
		t.Fatalf("unexpected domain ipv4 resolution: %+v", domV4)
	}
}

func TestSplitWSEarlyData(t *testing.T) {
	p1, ed1 := SplitWSEarlyData("/ws?ed=2560")
	if p1 != "/ws" || ed1 != 2560 {
		t.Fatalf("expected (/ws, 2560), got (%q, %d)", p1, ed1)
	}
	p2, ed2 := SplitWSEarlyData("/api/v2?token=abc&ed=2048")
	if p2 != "/api/v2?token=abc" || ed2 != 2048 {
		t.Fatalf("expected (/api/v2?token=abc, 2048), got (%q, %d)", p2, ed2)
	}
	p3, ed3 := SplitWSEarlyData("/plain")
	if p3 != "/plain" || ed3 != 0 {
		t.Fatalf("expected (/plain, 0), got (%q, %d)", p3, ed3)
	}
}

func TestClashAndURIRoundTripCompatibility(t *testing.T) {
	n1 := sampleVLESSNode()
	n2 := sampleTrojanHTTPUpgradeNode()

	// 1. Export Clash Verge YAML in dual mode (should emit 4 proxies total: v4 & v6 for each)
	clashExp, err := ExportNodes([]contract.CFRelayNode{n1, n2}, "clash", "dual", contract.TransportAuto)
	if err != nil {
		t.Fatalf("ExportNodes clash dual failed: %v", err)
	}
	if clashExp.Count != 4 {
		t.Fatalf("expected 4 dual-stack Clash entries, got %d", clashExp.Count)
	}
	if !strings.Contains(clashExp.Content, "v2ray-http-upgrade: true") {
		t.Fatalf("expected HTTPUpgrade Mihomo flag in Clash YAML:\n%s", clashExp.Content)
	}
	if !strings.Contains(clashExp.Content, `servername: "jp.example.com"`) || !strings.Contains(clashExp.Content, `sni: "sg.example.com"`) {
		t.Fatalf("expected VLESS servername and Trojan sni in Clash YAML:\n%s", clashExp.Content)
	}

	// Re-import exported Clash YAML
	parsedClash, err := ParseImportText(clashExp.Content)
	if err != nil {
		t.Fatalf("ParseImportText on exported Clash YAML failed: %v", err)
	}
	if len(parsedClash) != 4 {
		t.Fatalf("expected 4 nodes parsed back from Clash YAML, got %d", len(parsedClash))
	}
	if parsedClash[1].PreferredIPv6 != "2606:4700::6810:1234" || parsedClash[1].PreferredStack != contract.CFStackIPv6 {
		t.Fatalf("expected IPv6 node preserved from Clash YAML, got %+v", parsedClash[1])
	}
	if parsedClash[2].Protocol != contract.CFProtocolTrojan || parsedClash[2].Transport != contract.CFTransportHTTPUpgrade {
		t.Fatalf("expected Trojan HTTPUpgrade preserved from Clash YAML, got %+v", parsedClash[2])
	}

	// 2. Parse inline Clash flow YAML syntax
	inlineYAML := `proxies:
  - {name: "Flow-VLESS", type: vless, server: 104.18.1.2, port: 443, uuid: "aaaa-bbbb", tls: true, servername: "flow.example.com", client-fingerprint: firefox, network: ws, ws-opts: {path: "/fws", headers: {Host: "flow.example.com"}, v2ray-http-upgrade: true}}`
	flowParsed, err := ParseImportText(inlineYAML)
	if err != nil || len(flowParsed) != 1 {
		t.Fatalf("ParseImportText inline Clash YAML failed: %v (%+v)", err, flowParsed)
	}
	if flowParsed[0].Transport != contract.CFTransportHTTPUpgrade || flowParsed[0].PreferredIPv4 != "104.18.1.2" || flowParsed[0].Fingerprint != "firefox" {
		t.Fatalf("unexpected inline Clash node: %+v", flowParsed[0])
	}

	// 3. Export & Import standard share URIs (including IPv6 brackets and Base64 bundle)
	uriExp, err := ExportNodes([]contract.CFRelayNode{n1, n2}, "uri", "ipv6", contract.TransportIPv6)
	if err != nil {
		t.Fatalf("ExportNodes uri ipv6 failed: %v", err)
	}
	if !strings.Contains(uriExp.Content, "[2606:4700::6810:1234]:443") {
		t.Fatalf("expected bracketed IPv6 in URI export:\n%s", uriExp.Content)
	}
	b64Bundle := base64.StdEncoding.EncodeToString([]byte(uriExp.Content))
	parsedB64, err := ParseImportText(b64Bundle)
	if err != nil || len(parsedB64) != 2 {
		t.Fatalf("ParseImportText base64 URI bundle failed: %v (%+v)", err, parsedB64)
	}
	if parsedB64[0].PreferredIPv6 != "2606:4700::6810:1234" || parsedB64[1].Transport != contract.CFTransportHTTPUpgrade {
		t.Fatalf("unexpected URI round-trip nodes: %+v", parsedB64)
	}

	// 4. Export & Import sing-box JSON
	sbExp, err := ExportNodes([]contract.CFRelayNode{n1, n2}, "singbox", "active", contract.TransportAuto)
	if err != nil {
		t.Fatalf("ExportNodes singbox failed: %v", err)
	}
	parsedSB, err := ParseImportText(sbExp.Content)
	if err != nil || len(parsedSB) != 2 {
		t.Fatalf("ParseImportText sing-box JSON failed: %v (%+v)", err, parsedSB)
	}
	if parsedSB[0].Path != "/ws-tunnel?ed=2560" || parsedSB[1].Transport != contract.CFTransportHTTPUpgrade {
		t.Fatalf("unexpected sing-box JSON round-trip nodes: %+v", parsedSB)
	}
}

func TestOptimizerDualStackTwoStageRanking(t *testing.T) {
	opt := NewOptimizer()
	opt.stage1Fn = func(_ context.Context, seed candidateSeed) (int, string, error) {
		switch seed.Address {
		case "104.16.1.1":
			return 28, "SJC", nil // low ping, but will have low speed in stage 2
		case "104.16.2.2":
			return 45, "HKG", nil // slightly higher ping, very fast speed + SNI verified
		case "2606:4700::1":
			return 36, "NRT", nil
		case "2606:4700::2":
			return 0, "", errors.New("timeout")
		default:
			return 0, "", errors.New("unreachable")
		}
	}
	opt.stage2Fn = func(_ context.Context, seed candidateSeed, _ string) (float64, bool, error) {
		switch seed.Address {
		case "104.16.1.1":
			return 0.4, false, nil // throttled & SNI failed
		case "104.16.2.2":
			return 32.5, true, nil // fast & SNI verified
		case "2606:4700::1":
			return 26.8, true, nil
		default:
			return 0, false, errors.New("failed")
		}
	}

	resp, err := opt.Optimize(context.Background(), contract.CFOptimizeRequest{
		TargetStack:      contract.CFStackAuto,
		SourceMode:       "custom",
		CustomCandidates: "104.16.1.1:443#slow\n104.16.2.2\n[2606:4700::1]:443\n2606:4700::2",
		ServerName:       "jp.example.com",
		Port:             443,
	}, "")
	if err != nil {
		t.Fatalf("Optimize failed: %v", err)
	}
	if resp.BestIPv4 == nil || resp.BestIPv4.Address != "104.16.2.2" || resp.BestIPv4.ColoName != "HKG 香港" {
		t.Fatalf("expected 104.16.2.2 to win IPv4 ranking over throttled IP, got %+v", resp.BestIPv4)
	}
	if resp.BestIPv6 == nil || resp.BestIPv6.Address != "2606:4700::1" || resp.BestIPv6.ColoName != "NRT 东京" {
		t.Fatalf("expected 2606:4700::1 to win IPv6 ranking, got %+v", resp.BestIPv6)
	}
}

func TestOptimizerOnlinePayloadAndOfficialSampling(t *testing.T) {
	// Test JSON + CSV + plain extraction
	jsonPayload := []byte(`{"info":{"CT":[{"ip":"104.16.88.1"},{"ip":"172.64.99.2"}],"CM":[{"ip":"2606:4700::88"}]}}`)
	seeds, _ := ExtractCandidatesFromPayload(jsonPayload, 443)
	if len(seeds) != 3 {
		t.Fatalf("expected 3 IPs from JSON payload, got %d (%+v)", len(seeds), seeds)
	}

	csvPayload := []byte("IP 地址,已发送,已接收,丢包率,平均延迟,下载速度\n104.17.10.1,4,4,0.00,45.2,18.5\n[2606:4700::77]:8443,4,4,0.00,52.0,22.0\n")
	csvSeeds, _ := ExtractCandidatesFromPayload(csvPayload, 443)
	if len(csvSeeds) != 2 || csvSeeds[1].Port != 8443 {
		t.Fatalf("expected 2 IPs with port 8443 from CSV payload, got %+v", csvSeeds)
	}

	// Verify official CIDR sampling produces valid IPv4 & IPv6 addresses
	sampled := SampleOfficialCFIPs(true, true, 12)
	v4Count, v6Count := 0, 0
	for _, s := range sampled {
		ip := net.ParseIP(s)
		if ip == nil {
			t.Fatalf("invalid sampled IP: %q", s)
		}
		if ip.To4() != nil {
			v4Count++
		} else {
			v6Count++
		}
	}
	if v4Count < 8 || v6Count < 8 {
		t.Fatalf("expected balanced official IPv4/IPv6 sample, got v4=%d v6=%d", v4Count, v6Count)
	}
}
