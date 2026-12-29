package tailnet

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/singtail/singtail/internal/contract"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/types/key"
)

type fakePeerPingClient struct {
	mu      sync.Mutex
	scripts map[netip.Addr][]fakePingStep
	calls   map[netip.Addr]int
	status  *ipnstate.Status
}

type fakePingStep struct {
	res *ipnstate.PingResult
	err error
}

func (f *fakePeerPingClient) Ping(_ context.Context, ip netip.Addr, pingtype tailcfg.PingType) (*ipnstate.PingResult, error) {
	if pingtype != tailcfg.PingDisco {
		return nil, errors.New("unexpected ping type")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = make(map[netip.Addr]int)
	}
	idx := f.calls[ip]
	f.calls[ip] = idx + 1

	steps := f.scripts[ip]
	if idx >= len(steps) {
		return nil, context.DeadlineExceeded
	}
	return steps[idx].res, steps[idx].err
}

func (f *fakePeerPingClient) Status(_ context.Context) (*ipnstate.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status, nil
}

func (f *fakePeerPingClient) callCount(ip netip.Addr) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[ip]
}

func TestProbeNodesDiscoDirectUpgradeIPv6RelayAndTimeout(t *testing.T) {
	ipDirect := netip.MustParseAddr("100.122.144.54")
	ipV6 := netip.MustParseAddr("100.66.233.2")
	ipRelay := netip.MustParseAddr("100.91.77.63")
	ipTimeout := netip.MustParseAddr("100.91.77.99")

	client := &fakePeerPingClient{
		scripts: map[netip.Addr][]fakePingStep{
			// Round 1 via DERP triggers hole punch; Round 2 upgrades to IPv4 direct and stops early.
			ipDirect: {
				{res: &ipnstate.PingResult{DERPRegionID: 901, DERPRegionCode: "tok", LatencySeconds: 0.285}},
				{res: &ipnstate.PingResult{Endpoint: "141.11.138.251:41641", LatencySeconds: 0.132}},
				{res: &ipnstate.PingResult{Endpoint: "141.11.138.251:41641", LatencySeconds: 0.999}},
			},
			// Direct over public IPv6 on first attempt.
			ipV6: {
				{res: &ipnstate.PingResult{Endpoint: "[2a12:bec0:164:113c::1]:41641", LatencySeconds: 0.118}},
			},
			// Persistently stays on DERP relay across all attempts; picks lowest relay RTT.
			ipRelay: {
				{res: &ipnstate.PingResult{DERPRegionID: 20, DERPRegionCode: "hkg", LatencySeconds: 0.240}},
				{res: &ipnstate.PingResult{DERPRegionID: 20, DERPRegionCode: "hkg", LatencySeconds: 0.184}},
				{res: &ipnstate.PingResult{PeerRelay: "43.153.149.111:41641:vni:1", LatencySeconds: 0.210}},
			},
			// Every attempt times out.
			ipTimeout: {
				{err: context.DeadlineExceeded},
				{err: context.DeadlineExceeded},
				{err: context.DeadlineExceeded},
			},
		},
	}

	nodes := []contract.ExitNode{
		{ID: "n-direct", TailscaleIP: ipDirect.String(), Online: true, RelayMode: "中继", LatencyMs: 914},
		{ID: "n-ipv6", TailscaleIP: ipV6.String(), Online: true, RelayMode: "中继", LatencyMs: 1537},
		{ID: "n-relay", TailscaleIP: ipRelay.String(), Online: true, RelayMode: "直连", LatencyMs: 0},
		{ID: "n-timeout", TailscaleIP: ipTimeout.String(), Online: true, RelayMode: "直连", LatencyMs: 88},
		{ID: "n-offline", TailscaleIP: "100.91.77.100", Online: false, RelayMode: "中继", LatencyMs: 0},
	}

	cfg := discoProbeConfig{
		maxAttempts:     3,
		attemptTimeout:  200 * time.Millisecond,
		attemptInterval: 5 * time.Millisecond,
		totalBudget:     2 * time.Second,
	}

	outcomes := probeNodesDisco(context.Background(), client, nodes, cfg)

	if !outcomes["n-direct"].reached || nodes[0].RelayMode != "直连" || nodes[0].LatencyMs != 132 {
		t.Fatalf("expected IPv4 direct upgrade with 132ms, got node=%+v outcome=%+v", nodes[0], outcomes["n-direct"])
	}
	if gotCalls := client.callCount(ipDirect); gotCalls != 2 {
		t.Fatalf("expected probing to stop immediately after round 2 direct success, got %d calls", gotCalls)
	}

	if !outcomes["n-ipv6"].reached || nodes[1].RelayMode != "IPv6 直连" || !nodes[1].IPv6Capable || nodes[1].LatencyMs != 118 {
		t.Fatalf("expected IPv6 direct result, got node=%+v outcome=%+v", nodes[1], outcomes["n-ipv6"])
	}

	if !outcomes["n-relay"].reached || nodes[2].RelayMode != "中继" || nodes[2].LatencyMs != 184 {
		t.Fatalf("expected confirmed relay with lowest RTT 184ms, got node=%+v outcome=%+v", nodes[2], outcomes["n-relay"])
	}

	if outcomes["n-timeout"].reached || nodes[3].RelayMode != "直连" || nodes[3].LatencyMs != 88 {
		t.Fatalf("expected timed-out peer to preserve existing status, got node=%+v outcome=%+v", nodes[3], outcomes["n-timeout"])
	}

	if _, probedOffline := outcomes["n-offline"]; probedOffline {
		t.Fatalf("expected offline node not to be probed, got outcome=%+v", outcomes["n-offline"])
	}
}

func TestEnrichExitNodesReconcilesPostProbeStatusAndKnownIPs(t *testing.T) {
	ipSlow := netip.MustParseAddr("100.122.144.54")
	kSlow := key.NewNode().Public()

	client := &fakePeerPingClient{
		scripts: map[netip.Addr][]fakePingStep{
			ipSlow: {{err: context.DeadlineExceeded}},
		},
		status: &ipnstate.Status{
			Peer: map[key.NodePublic]*ipnstate.PeerStatus{
				kSlow: {
					HostName:     "sub2api-prod",
					TailscaleIPs: []netip.Addr{ipSlow},
					CurAddr:      "141.11.138.251:41641",
					Addrs:        []string{"141.11.138.251:41641", "[2a12:bec0:164:113c::1]:41641"},
				},
			},
		},
	}

	nodes := []contract.ExitNode{
		{ID: "n-slow", Hostname: "sub2api-prod", TailscaleIP: ipSlow.String(), Online: true, RelayMode: "中继"},
	}
	knownIPs := map[string]string{
		ipSlow.String(): "141.11.138.251",
	}

	// Only run reconciliation with minimal fake client (no real tsnet server).
	probedRelay := enrichExitNodesFromTsnet(context.Background(), nil, client, nil, nodes, knownIPs)

	if nodes[0].PublicIP != "141.11.138.251" {
		t.Fatalf("expected known public IP pre-populated, got %q", nodes[0].PublicIP)
	}
	if nodes[0].RelayMode != "直连" || !nodes[0].IPv6Capable || !probedRelay["n-slow"] {
		t.Fatalf("expected post-probe status reconciliation to mark direct + IPv6Capable, got node=%+v probed=%v", nodes[0], probedRelay["n-slow"])
	}
}

func TestApplyProbedNodeMetricsPrefersFreshLatencyAndPreservesOnTimeout(t *testing.T) {
	prev := contract.ExitNode{
		ID:          "n-1",
		PublicIP:    "141.11.138.251",
		RelayMode:   "中继",
		LatencyMs:   914,
		IPv6Capable: false,
	}
	freshDirect := contract.ExitNode{
		ID:          "n-1",
		PublicIP:    "",
		RelayMode:   "直连",
		LatencyMs:   135,
		IPv6Capable: true,
	}

	merged := applyProbedNodeMetrics(prev, freshDirect, true)
	if merged.PublicIP != "141.11.138.251" || merged.RelayMode != "直连" || merged.LatencyMs != 135 || !merged.IPv6Capable {
		t.Fatalf("expected fresh latency 135ms and direct mode to replace stale values, got %+v", merged)
	}

	// When a later refresh times out (probedRelay=false and latency=0), keep previously verified direct status & RTT.
	prevDirect := merged
	timedOutFresh := contract.ExitNode{
		ID:        "n-1",
		RelayMode: "中继",
		LatencyMs: 0,
	}
	kept := applyProbedNodeMetrics(prevDirect, timedOutFresh, false)
	if kept.RelayMode != "直连" || kept.LatencyMs != 135 || !kept.IPv6Capable {
		t.Fatalf("expected timed-out refresh to preserve verified direct status and latency, got %+v", kept)
	}

	// When probe genuinely confirms relay across all rounds (probedRelay=true), update to relay and fresh relay RTT.
	confirmedRelayFresh := contract.ExitNode{
		ID:        "n-1",
		RelayMode: "中继",
		LatencyMs: 245,
	}
	relayed := applyProbedNodeMetrics(prevDirect, confirmedRelayFresh, true)
	if relayed.RelayMode != "中继" || relayed.LatencyMs != 245 {
		t.Fatalf("expected confirmed relay result to update node, got %+v", relayed)
	}
}

func TestUpdateNodeLatencyAndProbeAllOrgsSkipsUnauthenticatedState(t *testing.T) {
	stateRoot := t.TempDir()
	coord := NewCoordinator(stateRoot,
		[]contract.Organization{{ID: "org-1", Name: "TestOrg", StateDir: filepath.Join(stateRoot, "ts-state-org-1")}},
		[]contract.ExitNode{{ID: "n-1", OrgID: "org-1", TailscaleIP: "100.122.144.54", Online: true, RelayMode: "中继", LatencyMs: 914}},
		false,
	)

	// Missing tailscaled.state file should skip quickly without error.
	updated, nodes := coord.ProbeAllOrgsFromTsnet(context.Background())
	if updated || len(nodes) != 1 || nodes[0].LatencyMs != 914 {
		t.Fatalf("expected ProbeAllOrgsFromTsnet to skip unauthenticated dir cleanly, got updated=%v nodes=%+v", updated, nodes)
	}

	// Empty state file also counts as unauthenticated.
	stateDir := filepath.Join(stateRoot, "ts-state-org-1")
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir stateDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stateDir, "tailscaled.state"), nil, 0o600); err != nil {
		t.Fatalf("write empty state: %v", err)
	}
	if hasAuthenticatedStateFile(stateDir) {
		t.Fatal("expected zero-byte tailscaled.state to be treated as unauthenticated")
	}

	coord.UpdateNodeLatency("n-1", 128)
	coord.UpdateNodeLatency("n-1", 0) // non-positive must be ignored
	got := coord.ListExitNodes()
	if got[0].LatencyMs != 128 {
		t.Fatalf("expected UpdateNodeLatency to set 128ms and ignore 0, got %d", got[0].LatencyMs)
	}
}
