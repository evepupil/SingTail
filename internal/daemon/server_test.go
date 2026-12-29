package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/singtail/singtail/internal/contract"
	"github.com/singtail/singtail/internal/engine"
)

func doReq(t *testing.T, handler http.Handler, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var rBody io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request %s %s: %v", method, target, err)
		}
		rBody = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, target, rBody)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func decodeSnapshot(t *testing.T, rec *httptest.ResponseRecorder) contract.DashboardSnapshot {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}
	var snap contract.DashboardSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &snap); err != nil {
		t.Fatalf("decode snapshot: %v (body: %s)", err, rec.Body.String())
	}
	return snap
}

func newDemoServer(t *testing.T, dataDir string) *Server {
	t.Helper()
	srv, err := NewServerWithOptions(Options{
		DataDir:  dataDir,
		DemoMode: true,
	})
	if err != nil {
		t.Fatalf("NewServerWithOptions(demo) failed: %v", err)
	}
	return srv
}

func TestDaemonProductionZeroMockInitialStateAndOrgDelete(t *testing.T) {
	dataDir := t.TempDir()
	srv, err := NewServer(dataDir, nil, false)
	if err != nil {
		t.Fatalf("NewServer production mode failed: %v", err)
	}
	defer func() { _ = srv.Close() }()

	snapRec := doReq(t, srv, http.MethodGet, "/api/snapshot?period=live", nil)
	if gotBuild := snapRec.Header().Get("X-SingTail-Build"); gotBuild != DaemonBuildTag {
		t.Fatalf("expected X-SingTail-Build header %q, got %q", DaemonBuildTag, gotBuild)
	}
	snap := decodeSnapshot(t, snapRec)
	if snap.TunEnabled {
		t.Fatal("expected TunEnabled=false in fresh production state")
	}
	if len(snap.Orgs) != 0 {
		t.Fatalf("expected 0 orgs in fresh production mode, got %d", len(snap.Orgs))
	}
	if len(snap.ExitNodes) != 0 {
		t.Fatalf("expected 0 exit nodes in fresh production mode, got %d", len(snap.ExitNodes))
	}
	if len(snap.Connections) != 0 {
		t.Fatalf("expected 0 connections in fresh production mode, got %d", len(snap.Connections))
	}
	if snap.Traffic.TotalGB != 0 {
		t.Fatalf("expected 0 TotalGB in fresh production mode, got %v", snap.Traffic.TotalGB)
	}
	for i, v := range snap.Traffic.LiveDownHistory {
		if v != 0 {
			t.Fatalf("expected LiveDownHistory[%d] == 0, got %v", i, v)
		}
	}
	for _, r := range snap.Rules {
		if r.Hits != 0 {
			t.Fatalf("expected rule %s Hits == 0, got %d", r.ID, r.Hits)
		}
	}

	// Missing session poll returns 404; missing sessionId param returns 400.
	badPoll := doReq(t, srv, http.MethodGet, "/api/orgs/login/poll", nil)
	if badPoll.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when sessionId missing, got %d", badPoll.Code)
	}
	missingPoll := doReq(t, srv, http.MethodGet, "/api/orgs/login/poll?sessionId=nonexistent", nil)
	if missingPoll.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown sessionId, got %d", missingPoll.Code)
	}

	// Importing a nonexistent dir returns 400.
	badImport := doReq(t, srv, http.MethodPost, "/api/orgs/import-dir", contract.ImportOrgStateDirRequest{
		SourceDir: filepath.Join(dataDir, "missing-dir"),
	})
	if badImport.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing import-dir, got %d", badImport.Code)
	}

	// Register a test org via /api/orgs, verify it persists, then remove it via DELETE /api/orgs?id=...
	snap = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/orgs", contract.AddOrgRequest{
		Name:         "Prod Test Org",
		Account:      "ops@prod.example",
		NodeHostname: "prod-exit-01",
		PublicIP:     "198.51.100.77",
		Region:       "JP · Tokyo",
	}))
	if len(snap.Orgs) != 1 || len(snap.ExitNodes) != 1 {
		t.Fatalf("expected 1 org and 1 exit node, got orgs=%d nodes=%d", len(snap.Orgs), len(snap.ExitNodes))
	}
	orgID := snap.Orgs[0].ID

	snap = decodeSnapshot(t, doReq(t, srv, http.MethodDelete, "/api/orgs?id="+orgID, nil))
	if len(snap.Orgs) != 0 || len(snap.ExitNodes) != 0 || snap.ActiveExitID != "" || snap.TunEnabled {
		t.Fatalf("expected org and active exit cleared after DELETE /api/orgs, got orgs=%d nodes=%d active=%q tun=%v",
			len(snap.Orgs), len(snap.ExitNodes), snap.ActiveExitID, snap.TunEnabled)
	}

	// Verify state.json reflects empty orgs after delete.
	stateRaw, err := os.ReadFile(filepath.Join(dataDir, "state.json"))
	if err != nil {
		t.Fatalf("read state.json: %v", err)
	}
	if strings.Contains(string(stateRaw), orgID) {
		t.Fatalf("removed org %s still present in state.json", orgID)
	}
}

func TestDaemonSnapshotPeriodsAndPersistence(t *testing.T) {
	dataDir := t.TempDir()
	srv := newDemoServer(t, dataDir)

	periods := []contract.TrafficPeriodKey{
		contract.PeriodLive,
		contract.PeriodDay,
		contract.PeriodWeek,
		contract.PeriodMonth30,
		contract.PeriodMonthly,
	}
	for _, p := range periods {
		rec := doReq(t, srv, http.MethodGet, "/api/snapshot?period="+string(p), nil)
		snap := decodeSnapshot(t, rec)
		if snap.Traffic.Period != p {
			t.Fatalf("expected period %s, got %s", p, snap.Traffic.Period)
		}
		if snap.Traffic.TotalGB <= 0 {
			t.Fatalf("expected seeded positive traffic for period %s, got %v", p, snap.Traffic.TotalGB)
		}
		if len(snap.Orgs) < 2 || len(snap.ExitNodes) < 5 {
			t.Fatalf("expected seeded orgs/nodes, got orgs=%d nodes=%d", len(snap.Orgs), len(snap.ExitNodes))
		}
	}

	badPeriod := doReq(t, srv, http.MethodGet, "/api/snapshot?period=invalid", nil)
	if badPeriod.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid period, got %d", badPeriod.Code)
	}

	snap := decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/tun", contract.SetTunRequest{Enabled: false}))
	if snap.TunEnabled {
		t.Fatal("expected tunEnabled to be false")
	}

	snap = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/mode", contract.SetModeRequest{Mode: contract.ModeGlobal}))
	if snap.RoutingMode != contract.ModeGlobal {
		t.Fatalf("expected routingMode global, got %s", snap.RoutingMode)
	}

	nextSettings := snap.Settings
	nextSettings.AutoVerifyIP = false
	nextSettings.FallbackProxyAddr = "127.0.0.1:7898"
	snap = decodeSnapshot(t, doReq(t, srv, http.MethodPut, "/api/settings", nextSettings))
	if snap.Settings.AutoVerifyIP || snap.Settings.FallbackProxyAddr != "127.0.0.1:7898" {
		t.Fatalf("settings update not reflected: %+v", snap.Settings)
	}

	if err := srv.Close(); err != nil {
		t.Fatalf("Close failed: %v", err)
	}

	// Re-open on same dataDir and verify persistence.
	reopened := newDemoServer(t, dataDir)
	defer func() { _ = reopened.Close() }()

	restored := decodeSnapshot(t, doReq(t, reopened, http.MethodGet, "/api/snapshot", nil))
	if restored.TunEnabled {
		t.Fatal("expected persisted tunEnabled=false")
	}
	if restored.RoutingMode != contract.ModeGlobal {
		t.Fatalf("expected persisted mode=global, got %s", restored.RoutingMode)
	}
	if restored.Settings.AutoVerifyIP || restored.Settings.FallbackProxyAddr != "127.0.0.1:7898" {
		t.Fatalf("expected persisted settings, got %+v", restored.Settings)
	}
}

func TestDaemonExitSwitchRollbackPingAndBanner(t *testing.T) {
	srv := newDemoServer(t, t.TempDir())
	defer func() { _ = srv.Close() }()

	// Switch to healthy Hong Kong node.
	snap := decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/exit/switch", contract.SwitchExitRequest{
		ExitID: "ts-hk-cloud",
	}))
	if snap.ActiveExitID != "ts-hk-cloud" {
		t.Fatalf("expected activeExitId ts-hk-cloud, got %s", snap.ActiveExitID)
	}
	if snap.BannerNotice != nil {
		t.Fatalf("expected no banner on healthy switch, got %+v", snap.BannerNotice)
	}

	// Switch to unhealthy node -> must return 200 with rollback banner and restore ts-hk-cloud.
	snap = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/exit/switch", contract.SwitchExitRequest{
		ExitID: "ts-us-broken",
	}))
	if snap.ActiveExitID != "ts-hk-cloud" {
		t.Fatalf("expected rollback to ts-hk-cloud, got %s", snap.ActiveExitID)
	}
	if snap.BannerNotice == nil || snap.BannerNotice.Kind != "rollback" {
		t.Fatalf("expected rollback banner, got %+v", snap.BannerNotice)
	}

	// Dismiss banner.
	snap = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/banner/dismiss", map[string]any{}))
	if snap.BannerNotice != nil {
		t.Fatalf("expected banner cleared, got %+v", snap.BannerNotice)
	}

	// Ping nodes.
	snap = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/exit/ping", map[string]any{}))
	if len(snap.ExitNodes) == 0 {
		t.Fatal("expected exit nodes after ping")
	}
}

func TestDaemonRulesQuickRuleProvidersOrgsAndExport(t *testing.T) {
	srv := newDemoServer(t, t.TempDir())
	defer func() { _ = srv.Close() }()

	initial := decodeSnapshot(t, doReq(t, srv, http.MethodGet, "/api/snapshot", nil))
	initialRuleCount := len(initial.Rules)

	// Add rule.
	snap := decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/rules", contract.AddRuleRequest{
		Type:    contract.RuleDomainSuffix,
		Payload: "example.org",
		Action:  contract.ActionDirect,
	}))
	if len(snap.Rules) != initialRuleCount+1 {
		t.Fatalf("expected %d rules, got %d", initialRuleCount+1, len(snap.Rules))
	}
	addedRule := snap.Rules[2]
	if addedRule.Payload != "example.org" || !addedRule.Enabled {
		t.Fatalf("unexpected added rule at index 2: %+v", addedRule)
	}

	// Toggle rule.
	snap = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/rules/toggle", contract.ToggleRuleRequest{
		RuleID: addedRule.ID,
	}))
	if snap.Rules[2].Enabled {
		t.Fatal("expected added rule to be disabled after toggle")
	}

	// Move rule down (+1) then back up (-1).
	snap = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/rules/move", contract.MoveRuleRequest{
		RuleID:    addedRule.ID,
		Direction: 1,
	}))
	if snap.Rules[3].ID != addedRule.ID {
		t.Fatalf("expected rule moved to index 3, got %s", snap.Rules[3].ID)
	}
	snap = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/rules/move", contract.MoveRuleRequest{
		RuleID:    addedRule.ID,
		Direction: -1,
	}))
	if snap.Rules[2].ID != addedRule.ID {
		t.Fatalf("expected rule moved back to index 2, got %s", snap.Rules[2].ID)
	}

	// Locked built-in rule cannot be deleted.
	delLocked := doReq(t, srv, http.MethodDelete, "/api/rules?id=builtin-head-1", nil)
	if delLocked.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting locked rule, got %d", delLocked.Code)
	}

	// Delete custom rule.
	snap = decodeSnapshot(t, doReq(t, srv, http.MethodDelete, "/api/rules?id="+addedRule.ID, nil))
	if len(snap.Rules) != initialRuleCount {
		t.Fatalf("expected %d rules after delete, got %d", initialRuleCount, len(snap.Rules))
	}

	// Import rules.
	snap = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/rules/import", contract.ImportRulesRequest{
		RawText: "rules:\n  - DOMAIN-SUFFIX,claude.ai,PROXY\n  - PROCESS-NAME,slack.exe,DIRECT\n",
	}))
	if len(snap.Rules) != initialRuleCount+2 {
		t.Fatalf("expected %d rules after import, got %d", initialRuleCount+2, len(snap.Rules))
	}

	// Quick rule from live connection.
	snap = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/connections/quick-rule", contract.QuickRouteRequest{
		ConnID:    "c-101",
		MatchKind: "domain",
		Action:    contract.ActionDirect,
	}))
	var c101 contract.LiveConnection
	for _, c := range snap.Connections {
		if c.ID == "c-101" {
			c101 = c
			break
		}
	}
	if c101.RouteAction != contract.ActionDirect || !strings.Contains(c101.MatchedRule, "api.anthropic.com") {
		t.Fatalf("quick rule did not update connection c-101: %+v", c101)
	}

	// Add & refresh provider.
	provCount := len(snap.Providers)
	snap = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/providers", contract.AddProviderRequest{
		Tag:        "geosite-custom",
		SourceName: "Local",
		URL:        "https://example.com/custom.srs",
	}))
	if len(snap.Providers) != provCount+1 {
		t.Fatalf("expected %d providers, got %d", provCount+1, len(snap.Providers))
	}
	snap = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/providers/refresh", map[string]any{}))
	if len(snap.Providers) != provCount+1 {
		t.Fatalf("unexpected provider count after refresh: %d", len(snap.Providers))
	}

	// Add & sync org.
	orgCount := len(snap.Orgs)
	snap = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/orgs", contract.AddOrgRequest{
		Name:         "Lab Tailnet",
		Account:      "lab@example.com",
		NodeHostname: "lab-exit-01",
		PublicIP:     "198.51.100.42",
		Region:       "JP · Osaka",
	}))
	if len(snap.Orgs) != orgCount+1 {
		t.Fatalf("expected %d orgs, got %d", orgCount+1, len(snap.Orgs))
	}
	newOrgID := snap.Orgs[len(snap.Orgs)-1].ID
	snap = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/orgs/sync", map[string]string{"orgId": newOrgID}))
	if snap.Orgs[len(snap.Orgs)-1].LastSync != "刚刚" {
		t.Fatalf("expected LastSync 刚刚, got %s", snap.Orgs[len(snap.Orgs)-1].LastSync)
	}

	// Sanitized export must exclude locked rules and org state.
	exportRec := doReq(t, srv, http.MethodGet, "/api/export", nil)
	if exportRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on export, got %d", exportRec.Code)
	}
	var exported contract.SanitizedExport
	if err := json.Unmarshal(exportRec.Body.Bytes(), &exported); err != nil {
		t.Fatalf("decode export: %v", err)
	}
	if len(exported.CustomRules) == 0 || len(exported.Providers) != len(snap.Providers) {
		t.Fatalf("unexpected sanitized export counts: rules=%d providers=%d", len(exported.CustomRules), len(exported.Providers))
	}
	rawExport := exportRec.Body.String()
	for _, secret := range []string{"ts-state", "alex.dev@gmail.com", "ops@golfjoy.io", "builtin-head-1"} {
		if strings.Contains(rawExport, secret) {
			t.Fatalf("sanitized export leaked %q: %s", secret, rawExport)
		}
	}
}

func TestDaemonStaticSPAAndOriginProtection(t *testing.T) {
	staticFS := fstest.MapFS{
		"index.html":            {Data: []byte("<!doctype html><html><body>SingTail SPA</body></html>")},
		"assets/app.js":         {Data: []byte("console.log('singtail');")},
		"assets/styles/app.css": {Data: []byte("body{color:#fff}")},
	}

	srv, err := NewServerWithOptions(Options{
		DataDir:  t.TempDir(),
		StaticFS: staticFS,
		DemoMode: true,
	})
	if err != nil {
		t.Fatalf("NewServerWithOptions failed: %v", err)
	}
	defer func() { _ = srv.Close() }()

	// Root serves index.html.
	rootRec := doReq(t, srv, http.MethodGet, "/", nil)
	if rootRec.Code != http.StatusOK || !strings.Contains(rootRec.Body.String(), "SingTail SPA") {
		t.Fatalf("unexpected root response: %d %s", rootRec.Code, rootRec.Body.String())
	}

	// Existing static asset serves directly.
	jsRec := doReq(t, srv, http.MethodGet, "/assets/app.js", nil)
	if jsRec.Code != http.StatusOK || !strings.Contains(jsRec.Body.String(), "console.log") {
		t.Fatalf("unexpected static js response: %d %s", jsRec.Code, jsRec.Body.String())
	}

	// Unknown non-API route falls back to SPA index.html.
	spaRec := doReq(t, srv, http.MethodGet, "/rules", nil)
	if spaRec.Code != http.StatusOK || !strings.Contains(spaRec.Body.String(), "SingTail SPA") {
		t.Fatalf("expected SPA fallback for /rules, got %d %s", spaRec.Code, spaRec.Body.String())
	}

	// Unknown /api/ route returns JSON 404 without SPA fallback.
	api404 := doReq(t, srv, http.MethodGet, "/api/unknown", nil)
	if api404.Code != http.StatusNotFound || !strings.Contains(api404.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("expected JSON 404 for unknown API, got %d %s", api404.Code, api404.Body.String())
	}

	// Cross-origin request from external site or sandboxed null origin is blocked.
	for _, blockedOrigin := range []string{"https://evil.example", "null"} {
		evilReq := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
		evilReq.Header.Set("Origin", blockedOrigin)
		evilRec := httptest.NewRecorder()
		srv.ServeHTTP(evilRec, evilReq)
		if evilRec.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for origin %q, got %d", blockedOrigin, evilRec.Code)
		}
	}

	// POST/PUT with request body requires application/json Content-Type.
	plainPost := httptest.NewRequest(http.MethodPost, "/api/tun", strings.NewReader(`{"enabled":false}`))
	plainPost.Header.Set("Content-Type", "text/plain")
	plainRec := httptest.NewRecorder()
	srv.ServeHTTP(plainRec, plainPost)
	if plainRec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for text/plain POST body, got %d", plainRec.Code)
	}

	plainPut := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(`{}`))
	plainPutRec := httptest.NewRecorder()
	srv.ServeHTTP(plainPutRec, plainPut)
	if plainPutRec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("expected 415 for PUT body without application/json Content-Type, got %d", plainPutRec.Code)
	}

	// Loopback Vite dev origin is allowed.
	devReq := httptest.NewRequest(http.MethodGet, "/api/snapshot", nil)
	devReq.Header.Set("Origin", "http://localhost:5173")
	devRec := httptest.NewRecorder()
	srv.ServeHTTP(devRec, devReq)
	if devRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for localhost origin, got %d", devRec.Code)
	}
}

func TestDaemonConcurrency(t *testing.T) {
	srv := newDemoServer(t, t.TempDir())
	defer func() { _ = srv.Close() }()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_ = doReq(t, srv, http.MethodGet, "/api/snapshot", nil)
			_ = doReq(t, srv, http.MethodPost, "/api/tun", contract.SetTunRequest{Enabled: idx%2 == 0})
			_ = doReq(t, srv, http.MethodPost, "/api/exit/ping", map[string]any{})
		}(i)
	}
	wg.Wait()
}

func TestProbeAndSavePublicIPSkipsDirectMode(t *testing.T) {
	srv, err := NewServer(t.TempDir(), nil, false)
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	defer func() { _ = srv.Close() }()

	snap := decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/orgs", contract.AddOrgRequest{
		Name:         "Direct Guard Org",
		Account:      "ops@example.com",
		NodeHostname: "guard-exit",
		PublicIP:     "43.153.149.111",
		Region:       "HK",
	}))
	exitID := snap.ExitNodes[0].ID

	_ = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/tun", contract.SetTunRequest{Enabled: true}))
	_ = decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/mode", contract.SetModeRequest{Mode: contract.ModeDirect}))

	srv.probeAndSavePublicIPAsync(exitID)

	after := decodeSnapshot(t, doReq(t, srv, http.MethodGet, "/api/snapshot", nil))
	if after.ExitNodes[0].PublicIP != "43.153.149.111" {
		t.Fatalf("expected direct mode to preserve PublicIP 43.153.149.111, got %q", after.ExitNodes[0].PublicIP)
	}
}

func TestFormatTunStartErrorAndOfflineBanner(t *testing.T) {
	msg := formatTunStartError("圣何塞节点", errors.New("出口未能连通公网（Tailscale 出口暂未连通），未开启虚拟网卡: "+context.DeadlineExceeded.Error()))
	if strings.Contains(msg, "context deadline exceeded") {
		t.Fatalf("expected raw context deadline error stripped, got %q", msg)
	}
	if !strings.Contains(msg, "圣何塞节点") || !strings.Contains(msg, "已保持关闭") {
		t.Fatalf("unexpected formatted tun start error: %q", msg)
	}

	privMsg := formatTunStartError("圣何塞节点", errors.New("启动虚拟网卡失败（需要管理员/系统服务权限）: access denied"))
	if !strings.Contains(privMsg, "管理员/系统服务权限") {
		t.Fatalf("expected privilege error preserved, got %q", privMsg)
	}

	srv, err := NewServerWithOptions(Options{
		DataDir:          t.TempDir(),
		RealNetworkProbe: true,
		DemoMode:         false,
	})
	if err != nil {
		t.Fatalf("NewServerWithOptions failed: %v", err)
	}
	defer func() { _ = srv.Close() }()

	// When no online exit nodes exist, POST /api/tun fails fast and records a rollback BannerNotice.
	rec := doReq(t, srv, http.MethodPost, "/api/tun", contract.SetTunRequest{Enabled: true})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when no online exit nodes exist, got %d: %s", rec.Code, rec.Body.String())
	}
	snap := decodeSnapshot(t, doReq(t, srv, http.MethodGet, "/api/snapshot", nil))
	if snap.TunEnabled || snap.TunPending {
		t.Fatalf("expected TunEnabled=false and TunPending=false, got enabled=%v pending=%v", snap.TunEnabled, snap.TunPending)
	}
	if snap.BannerNotice == nil || snap.BannerNotice.Kind != "rollback" {
		t.Fatalf("expected persistent rollback banner on failed tun start, got %+v", snap.BannerNotice)
	}

	// Simulate in-flight tun transition lock returning 409 immediately instead of queueing.
	srv.tunMu.Lock()
	conflictRec := doReq(t, srv, http.MethodPost, "/api/tun", contract.SetTunRequest{Enabled: true})
	srv.tunMu.Unlock()
	if conflictRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 while tun toggle already in flight, got %d", conflictRec.Code)
	}
}

func TestDaemonUpdateNetworkTuningSettingsAndValidation(t *testing.T) {
	dataDir := t.TempDir()
	srv, err := NewServer(dataDir, nil, false)
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	defer func() { _ = srv.Close() }()

	initial := decodeSnapshot(t, doReq(t, srv, http.MethodGet, "/api/snapshot", nil))
	if initial.Settings.TunMTU != 1400 || !initial.Settings.TunExcludePrivate || initial.Settings.SniffTimeoutMs != 150 {
		t.Fatalf("unexpected initial tuning settings: %+v", initial.Settings)
	}

	// Invalid MTU and CIDR return 400 without mutating stored settings.
	badMTU := initial.Settings.Clone()
	badMTU.TunMTU = 1100
	if rec := doReq(t, srv, http.MethodPut, "/api/settings", badMTU); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid MTU, got %d: %s", rec.Code, rec.Body.String())
	}

	badCIDR := initial.Settings.Clone()
	badCIDR.TunExcludeCIDRs = []string{"bad-subnet"}
	if rec := doReq(t, srv, http.MethodPut, "/api/settings", badCIDR); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid CIDR, got %d: %s", rec.Code, rec.Body.String())
	}

	// Valid update persists to state.json and appears in sanitized export.
	updated := initial.Settings.Clone()
	updated.TunMTU = 1480
	updated.TunStack = "gvisor"
	updated.TunExcludeCIDRs = []string{"192.168.88.0/24"}
	updated.SniffTimeoutMs = 0
	updated.FindProcess = false
	updated.CnDNSServer = "https://doh.pub/dns-query"
	updated.ProxyDNSServer = "https://8.8.8.8/dns-query"
	updated.BlockVideoP2P = true

	after := decodeSnapshot(t, doReq(t, srv, http.MethodPut, "/api/settings", updated))
	if after.Settings.TunMTU != 1480 || after.Settings.TunStack != "gvisor" || after.Settings.SniffTimeoutMs != 0 || after.Settings.FindProcess || !after.Settings.BlockVideoP2P {
		t.Fatalf("updated settings not reflected in snapshot: %+v", after.Settings)
	}
	if len(after.Settings.TunExcludeCIDRs) != 1 || after.Settings.TunExcludeCIDRs[0] != "192.168.88.0/24" {
		t.Fatalf("updated custom CIDRs not reflected: %+v", after.Settings.TunExcludeCIDRs)
	}

	// Partial JSON update preserves untouched tuning fields.
	partial := decodeSnapshot(t, doReq(t, srv, http.MethodPut, "/api/settings", map[string]any{
		"autoVerifyIp": false,
	}))
	if partial.Settings.AutoVerifyIP || partial.Settings.TunMTU != 1480 || !partial.Settings.BlockVideoP2P {
		t.Fatalf("partial settings update clobbered existing fields: %+v", partial.Settings)
	}
}

func TestMatchConflictingSingBoxProcess(t *testing.T) {
	ownBin := `C:\Program Files\SingTail\bin\sing-box.exe`
	extBin := `C:\OtherApp\sing-box.exe`

	if p, own := matchConflictingSingBoxProcess([]contract.RunningApp{{Process: "chrome.exe", Path: `C:\Chrome\chrome.exe`}}, ownBin); p != "" || own {
		t.Fatalf("expected no conflict, got path=%q own=%v", p, own)
	}

	if p, own := matchConflictingSingBoxProcess([]contract.RunningApp{{Process: "sing-box.exe", Path: ownBin}}, ownBin); p == "" || !own {
		t.Fatalf("expected same-binary orphan conflict, got path=%q own=%v", p, own)
	}

	if p, own := matchConflictingSingBoxProcess([]contract.RunningApp{{Process: "sing-box.exe", Path: extBin}}, ownBin); p != extBin || own {
		t.Fatalf("expected external binary conflict, got path=%q own=%v", p, own)
	}
}

func TestDaemonNonDisruptivePingPlanB(t *testing.T) {
	dataDir := t.TempDir()
	srv, err := NewServer(dataDir, nil, false)
	if err != nil {
		t.Fatalf("NewServer failed: %v", err)
	}
	defer func() { _ = srv.Close() }()

	added := decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/orgs", contract.AddOrgRequest{
		Name:         "Tokyo Org",
		Account:      "ops@tokyo.example",
		NodeHostname: "sub2api-prod",
		PublicIP:     "141.11.138.251",
		Region:       "TOK",
	}))
	if len(added.ExitNodes) != 1 {
		t.Fatalf("expected 1 exit node, got %d", len(added.ExitNodes))
	}
	orgID := added.Orgs[0].ID
	exitID := added.ExitNodes[0].ID

	// Inject active-endpoint delay prober (Plan B: live core path without restarting sing-box).
	var probedOrg string
	srv.delayProbeFn = func(_ context.Context, targetOrg string) (int, error) {
		probedOrg = targetOrg
		return 136, nil
	}

	snap := decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/exit/ping", map[string]any{}))
	if probedOrg != orgID {
		t.Fatalf("expected active org %q to be measured, got %q", orgID, probedOrg)
	}
	if len(snap.ExitNodes) != 1 || snap.ExitNodes[0].ID != exitID || snap.ExitNodes[0].LatencyMs != 136 {
		t.Fatalf("expected active exit latency updated to 136ms, got %+v", snap.ExitNodes)
	}

	// Verify updated latency was persisted to state.json.
	rawState, err := os.ReadFile(filepath.Join(dataDir, "state.json"))
	if err != nil {
		t.Fatalf("read persisted state.json: %v", err)
	}
	if !strings.Contains(string(rawState), `"latencyMs": 136`) {
		t.Fatalf("expected persisted state.json to contain latencyMs 136, got: %s", string(rawState))
	}
}

func TestDaemonDualProxyModeSettingsAndReloadMatrix(t *testing.T) {
	dataDir := t.TempDir()
	srv := newDemoServer(t, dataDir)
	defer func() { _ = srv.Close() }()

	snap := decodeSnapshot(t, doReq(t, srv, http.MethodGet, "/api/snapshot", nil))
	if snap.Settings.ProxyMode != contract.ProxyModeTun || snap.Settings.MixedPort != 17899 || !snap.Settings.AutoSystemProxy {
		t.Fatalf("unexpected initial proxy mode settings: %+v", snap.Settings)
	}

	// Reject invalid proxyMode and conflicting mixedPort.
	badMode := doReq(t, srv, http.MethodPut, "/api/settings", map[string]any{"proxyMode": "invalid"})
	if badMode.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid proxyMode, got %d", badMode.Code)
	}
	badPort := doReq(t, srv, http.MethodPut, "/api/settings", map[string]any{"mixedPort": 4189})
	if badPort.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for reserved mixedPort 4189, got %d", badPort.Code)
	}

	// Switch to mixed mode with custom port and autoSystemProxy=false.
	updated := decodeSnapshot(t, doReq(t, srv, http.MethodPut, "/api/settings", map[string]any{
		"proxyMode":       "mixed",
		"mixedPort":       18901,
		"autoSystemProxy": false,
	}))
	if updated.Settings.ProxyMode != contract.ProxyModeMixed || updated.Settings.MixedPort != 18901 || updated.Settings.AutoSystemProxy {
		t.Fatalf("mixed proxy mode update not applied: %+v", updated.Settings)
	}

	// Verify runtime reload matrix.
	baseTun := contract.DefaultSystemSettings()
	baseMixed := baseTun.Clone()
	baseMixed.ProxyMode = contract.ProxyModeMixed

	if !settingsRequireRuntimeReload(baseTun, baseMixed) {
		t.Fatal("switching ProxyMode from tun to mixed must require runtime reload")
	}

	mixedToggleSysProxy := baseMixed.Clone()
	mixedToggleSysProxy.AutoSystemProxy = !mixedToggleSysProxy.AutoSystemProxy
	if settingsRequireRuntimeReload(baseMixed, mixedToggleSysProxy) {
		t.Fatal("toggling AutoSystemProxy must not require sing-box restart")
	}

	mixedPortChange := baseMixed.Clone()
	mixedPortChange.MixedPort = 18902
	if !settingsRequireRuntimeReload(baseMixed, mixedPortChange) {
		t.Fatal("changing MixedPort must require runtime reload")
	}

	mixedTunOnlyChange := baseMixed.Clone()
	mixedTunOnlyChange.TunMTU = 1500
	mixedTunOnlyChange.TunExcludeCN = false
	if settingsRequireRuntimeReload(baseMixed, mixedTunOnlyChange) {
		t.Fatal("changing TUN-only parameters while in mixed mode must not restart sing-box")
	}

	tunMTUChange := baseTun.Clone()
	tunMTUChange.TunMTU = 1500
	if !settingsRequireRuntimeReload(baseTun, tunMTUChange) {
		t.Fatal("changing TunMTU while in TUN mode must require runtime reload")
	}
}

func TestCFRelayFullAPILifecycleAndSanitizedExport(t *testing.T) {
	srv, err := NewServerWithOptions(Options{
		DataDir:          t.TempDir(),
		RealNetworkProbe: false,
		DemoMode:         false,
	})
	if err != nil {
		t.Fatalf("NewServerWithOptions failed: %v", err)
	}
	defer func() { _ = srv.Close() }()

	// 1. Presets endpoint returns built-in optimization sources
	presetRec := doReq(t, srv, http.MethodGet, "/api/cf-relays/presets", nil)
	if presetRec.Code != http.StatusOK {
		t.Fatalf("GET /api/cf-relays/presets status=%d body=%s", presetRec.Code, presetRec.Body.String())
	}
	var presets []contract.CFOptimizePreset
	if err := json.Unmarshal(presetRec.Body.Bytes(), &presets); err != nil || len(presets) < 3 {
		t.Fatalf("unexpected presets response: %v %+v", err, presets)
	}

	// 2. Create a dual-stack VLESS CF relay node
	createRec := doReq(t, srv, http.MethodPost, "/api/cf-relays", map[string]any{
		"name":          "东京主力 CF",
		"protocol":      "vless",
		"transport":     "ws",
		"serverName":    "jp.example.com",
		"port":          443,
		"path":          "/ws?ed=2560",
		"uuid":          "11111111-2222-3333-4444-555555555555",
		"fingerprint":   "chrome",
		"preferredIpv4": "104.16.12.34",
		"preferredIpv6": "2606:4700::1234",
		"enabled":       true,
	})
	if createRec.Code != http.StatusOK {
		t.Fatalf("POST /api/cf-relays failed: %d %s", createRec.Code, createRec.Body.String())
	}
	snap := decodeSnapshot(t, createRec)
	if len(snap.CFRelays) != 1 || len(snap.ExitNodes) != 1 || snap.ExitNodes[0].Source != contract.ExitSourceCFRelay {
		t.Fatalf("expected 1 first-class CF relay exit node, got cf=%+v exits=%+v", snap.CFRelays, snap.ExitNodes)
	}
	cfID := snap.CFRelays[0].ID

	// 3. Import Clash Verge YAML (Trojan HTTPUpgrade)
	clashYAML := `proxies:
  - name: "新加坡 Clash"
    type: trojan
    server: "172.64.55.66"
    port: 443
    password: "super-secret-password"
    sni: "sg.example.com"
    client-fingerprint: edge
    network: ws
    ws-opts:
      path: "/hu"
      headers:
        Host: "sg.example.com"
      v2ray-http-upgrade: true
`
	impRec := doReq(t, srv, http.MethodPost, "/api/cf-relays/import", map[string]any{"rawText": clashYAML})
	if impRec.Code != http.StatusOK {
		t.Fatalf("POST /api/cf-relays/import failed: %d %s", impRec.Code, impRec.Body.String())
	}
	var impResp contract.ImportCFRelaysResponse
	if err := json.Unmarshal(impRec.Body.Bytes(), &impResp); err != nil || impResp.Imported != 1 {
		t.Fatalf("unexpected import response: %v %+v", err, impResp)
	}

	// 4. Export to Clash Verge YAML (dual-stack) and URI (IPv6)
	expClashRec := doReq(t, srv, http.MethodPost, "/api/cf-relays/export", map[string]any{
		"nodeId":  cfID,
		"format":  "clash",
		"variant": "dual",
	})
	if expClashRec.Code != http.StatusOK {
		t.Fatalf("POST /api/cf-relays/export clash failed: %d %s", expClashRec.Code, expClashRec.Body.String())
	}
	var expClash contract.ExportCFRelaysResponse
	if err := json.Unmarshal(expClashRec.Body.Bytes(), &expClash); err != nil || expClash.Count != 2 || !strings.Contains(expClash.Content, "2606:4700::1234") {
		t.Fatalf("unexpected clash export: %v %+v", err, expClash)
	}

	// 5. Switch active exit to imported CF relay node
	sgID := impResp.Nodes[0].ID
	swSnap := decodeSnapshot(t, doReq(t, srv, http.MethodPost, "/api/exit/switch", map[string]any{"exitId": sgID}))
	if swSnap.ActiveExitID != sgID {
		t.Fatalf("expected active exit switched to %s, got %s", sgID, swSnap.ActiveExitID)
	}

	// 6. Sanitized /api/export must never leak CF relay UUID or password
	sanitizedRec := doReq(t, srv, http.MethodGet, "/api/export", nil)
	sanitizedBody := sanitizedRec.Body.String()
	if strings.Contains(sanitizedBody, "11111111-2222-3333-4444-555555555555") || strings.Contains(sanitizedBody, "super-secret-password") {
		t.Fatalf("sanitized export leaked CF relay credentials:\n%s", sanitizedBody)
	}

	// 7. Traffic tracker attributes cf-<id> chains directly to cf-relay group + exact node ID
	var tracker TrafficDeltaTracker
	delta := tracker.Compute(contract.ModeRule, "cf-relay", engine.ClashConnectionsSnapshot{
		DownloadTotal: 4096,
		UploadTotal:   1024,
		ConnTraffic: []engine.ClashConnTraffic{
			{
				ID:          "conn-cf-1",
				Download:    4096,
				Upload:      1024,
				Chains:      []string{"默认出口", cfID},
				RouteAction: contract.ActionExit,
			},
		},
	})
	if delta.DownBytes != 4096 || len(delta.ByOrg) != 1 || delta.ByOrg[0].OrgID != "cf-relay" || delta.ByOrg[0].NodeID != cfID {
		t.Fatalf("unexpected CF traffic attribution: %+v", delta)
	}

	// 8. Delete CF relay node
	delSnap := decodeSnapshot(t, doReq(t, srv, http.MethodDelete, "/api/cf-relays?id="+sgID, nil))
	if len(delSnap.CFRelays) != 1 || delSnap.ActiveExitID != cfID {
		t.Fatalf("expected fallback to remaining CF relay after delete, got active=%s cf=%+v", delSnap.ActiveExitID, delSnap.CFRelays)
	}
}
