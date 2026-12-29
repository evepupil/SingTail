package tailnet

import (
	"context"
	"math"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/singtail/singtail/internal/contract"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
)

type peerPingClient interface {
	Ping(ctx context.Context, ip netip.Addr, pingtype tailcfg.PingType) (*ipnstate.PingResult, error)
	Status(ctx context.Context) (*ipnstate.Status, error)
}

type discoProbeConfig struct {
	maxAttempts     int
	attemptTimeout  time.Duration
	attemptInterval time.Duration
	totalBudget     time.Duration
}

var defaultDiscoProbeConfig = discoProbeConfig{
	maxAttempts:     5,
	attemptTimeout:  1500 * time.Millisecond,
	attemptInterval: 250 * time.Millisecond,
	totalBudget:     8 * time.Second,
}

type peerProbeOutcome struct {
	reached     bool
	relayMode   string
	latencyMs   int
	ipv6Capable bool
}

// enrichExitNodesFromTsnet pre-populates known public IPs, runs concurrent Tailscale DISCO
// hole-punch probes against all online exit nodes, fills missing public IPs via userspace HTTP,
// and reconciles final peer direct/relay status after traffic has flowed.
func enrichExitNodesFromTsnet(
	parentCtx context.Context,
	srv *tsnet.Server,
	lc peerPingClient,
	st *ipnstate.Status,
	nodes []contract.ExitNode,
	knownPublicIPs map[string]string,
) map[string]bool {
	probedRelay := make(map[string]bool, len(nodes))
	if len(nodes) == 0 {
		return probedRelay
	}

	if len(knownPublicIPs) > 0 {
		for i := range nodes {
			if strings.TrimSpace(nodes[i].PublicIP) != "" {
				continue
			}
			if ip := strings.TrimSpace(knownPublicIPs[nodes[i].ID]); ip != "" {
				nodes[i].PublicIP = ip
				continue
			}
			if ip := strings.TrimSpace(knownPublicIPs[nodes[i].TailscaleIP]); ip != "" {
				nodes[i].PublicIP = ip
			}
		}
	}

	if lc != nil {
		outcomes := probeNodesDisco(parentCtx, lc, nodes, defaultDiscoProbeConfig)
		for id, out := range outcomes {
			if out.reached {
				probedRelay[id] = true
			}
		}
	}

	if srv != nil && st != nil {
		if concreteLC, err := srv.LocalClient(); err == nil && concreteLC != nil {
			probeExitNodesViaTsnet(parentCtx, srv, concreteLC, st, nodes)
		}
	}

	if lc != nil {
		reconcileCtx, cancel := context.WithTimeout(nonNilContext(parentCtx), 2*time.Second)
		latestSt, err := lc.Status(reconcileCtx)
		cancel()
		if err == nil && latestSt != nil {
			reconcileNodesFromStatus(latestSt, nodes, probedRelay)
		}
	}

	return probedRelay
}

// probeNodesDisco runs concurrent multi-round Tailscale DISCO pings against every online exit node
// so NAT traversal has a chance to upgrade from DERP relay to a real direct UDP path before reading status.
func probeNodesDisco(
	parentCtx context.Context,
	client peerPingClient,
	nodes []contract.ExitNode,
	cfg discoProbeConfig,
) map[string]peerProbeOutcome {
	outcomes := make(map[string]peerProbeOutcome, len(nodes))
	if client == nil || len(nodes) == 0 {
		return outcomes
	}

	if cfg.maxAttempts <= 0 {
		cfg.maxAttempts = defaultDiscoProbeConfig.maxAttempts
	}
	if cfg.attemptTimeout <= 0 {
		cfg.attemptTimeout = defaultDiscoProbeConfig.attemptTimeout
	}
	if cfg.totalBudget <= 0 {
		cfg.totalBudget = defaultDiscoProbeConfig.totalBudget
	}

	budgetCtx, cancel := context.WithTimeout(nonNilContext(parentCtx), cfg.totalBudget)
	defer cancel()

	var mu sync.Mutex
	var wg sync.WaitGroup
	for i := range nodes {
		if !nodes[i].Online {
			continue
		}
		addr, err := netip.ParseAddr(strings.TrimSpace(nodes[i].TailscaleIP))
		if err != nil {
			continue
		}

		wg.Add(1)
		go func(idx int, targetAddr netip.Addr) {
			defer wg.Done()
			out := probeSingleNodeDisco(budgetCtx, client, targetAddr, cfg)
			mu.Lock()
			outcomes[nodes[idx].ID] = out
			if out.reached {
				if out.relayMode != "" {
					nodes[idx].RelayMode = out.relayMode
				}
				if out.latencyMs > 0 {
					nodes[idx].LatencyMs = out.latencyMs
				}
				if out.ipv6Capable {
					nodes[idx].IPv6Capable = true
				}
			}
			mu.Unlock()
		}(i, addr)
	}
	wg.Wait()
	return outcomes
}

func probeSingleNodeDisco(
	ctx context.Context,
	client peerPingClient,
	target netip.Addr,
	cfg discoProbeConfig,
) peerProbeOutcome {
	var outcome peerProbeOutcome

	for attempt := 0; attempt < cfg.maxAttempts; attempt++ {
		if ctx.Err() != nil {
			break
		}

		attemptCtx, cancel := context.WithTimeout(ctx, cfg.attemptTimeout)
		res, err := client.Ping(attemptCtx, target, tailcfg.PingDisco)
		cancel()

		if err == nil && res != nil && strings.TrimSpace(res.Err) == "" {
			ms := pingLatencyMs(res.LatencySeconds)

			if ep := strings.TrimSpace(res.Endpoint); ep != "" {
				outcome.reached = true
				if isPublicIPv6AddrPort(ep) {
					outcome.relayMode = "IPv6 直连"
					outcome.ipv6Capable = true
				} else {
					outcome.relayMode = "直连"
				}
				if ms > 0 {
					outcome.latencyMs = ms
				}
				// Direct path verified; stop probing this peer immediately.
				return outcome
			}

			if res.DERPRegionID > 0 || strings.TrimSpace(res.DERPRegionCode) != "" || strings.TrimSpace(res.PeerRelay) != "" {
				outcome.reached = true
				if outcome.relayMode == "" {
					outcome.relayMode = "中继"
				}
				if ms > 0 && (outcome.latencyMs == 0 || ms < outcome.latencyMs) {
					outcome.latencyMs = ms
				}
			}
		}

		if attempt+1 < cfg.maxAttempts && cfg.attemptInterval > 0 {
			timer := time.NewTimer(cfg.attemptInterval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return outcome
			case <-timer.C:
			}
		}
	}

	return outcome
}

// reconcileNodesFromStatus merges any freshly established peer direct endpoints and IPv6 capability
// observed in a post-probe Tailscale status snapshot.
func reconcileNodesFromStatus(st *ipnstate.Status, nodes []contract.ExitNode, probedRelay map[string]bool) {
	if st == nil || len(nodes) == 0 {
		return
	}

	peerByIP := make(map[string]*ipnstate.PeerStatus, len(st.Peer))
	peerByHost := make(map[string]*ipnstate.PeerStatus, len(st.Peer))
	for _, peer := range st.Peer {
		if peer == nil {
			continue
		}
		for _, ip := range peer.TailscaleIPs {
			peerByIP[ip.String()] = peer
		}
		if h := strings.ToLower(strings.TrimSpace(peer.HostName)); h != "" {
			peerByHost[h] = peer
		}
	}

	for i := range nodes {
		peer := peerByIP[strings.TrimSpace(nodes[i].TailscaleIP)]
		if peer == nil {
			peer = peerByHost[strings.ToLower(strings.TrimSpace(nodes[i].Hostname))]
		}
		if peer == nil {
			continue
		}

		if PeerHasPublicIPv6Endpoint(peer.Addrs, peer.CurAddr) {
			nodes[i].IPv6Capable = true
		}

		if cur := strings.TrimSpace(peer.CurAddr); cur != "" {
			if isPublicIPv6AddrPort(cur) {
				nodes[i].RelayMode = "IPv6 直连"
				nodes[i].IPv6Capable = true
			} else if nodes[i].RelayMode != "IPv6 直连" {
				nodes[i].RelayMode = "直连"
			}
			if probedRelay != nil {
				probedRelay[nodes[i].ID] = true
			}
		}
	}
}

// applyProbedNodeMetrics merges newly probed node metrics with previously persisted values:
// freshly measured latency and verified direct/relay status always take precedence over stale cache.
func applyProbedNodeMetrics(prev, fresh contract.ExitNode, probedRelay bool) contract.ExitNode {
	merged := fresh
	if strings.TrimSpace(merged.PublicIP) == "" && strings.TrimSpace(prev.PublicIP) != "" {
		merged.PublicIP = prev.PublicIP
	}
	if merged.LatencyMs <= 0 && prev.LatencyMs > 0 {
		merged.LatencyMs = prev.LatencyMs
	}
	if !merged.IPv6Capable && prev.IPv6Capable {
		merged.IPv6Capable = true
	}

	freshRelay := strings.TrimSpace(merged.RelayMode)
	prevRelay := strings.TrimSpace(prev.RelayMode)
	if !probedRelay && (freshRelay == "" || freshRelay == "中继") && prevRelay != "" {
		merged.RelayMode = prevRelay
	}
	return merged
}

func pingLatencyMs(seconds float64) int {
	if seconds <= 0 || math.IsNaN(seconds) || math.IsInf(seconds, 0) {
		return 0
	}
	ms := int(math.Round(seconds * 1000))
	if ms < 1 {
		return 1
	}
	return ms
}

func hasAuthenticatedStateFile(stateDir string) bool {
	trimmed := strings.TrimSpace(stateDir)
	if trimmed == "" {
		return false
	}
	info, err := os.Stat(filepath.Join(filepath.FromSlash(trimmed), "tailscaled.state"))
	return err == nil && !info.IsDir() && info.Size() > 0
}
