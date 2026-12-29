package cfrelay

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/singtail/singtail/internal/contract"
)

const (
	defaultSamplePerFamily = 28
	defaultSpeedTestCount  = 5
	stage1Concurrency      = 16
	stage1Timeout          = 2500 * time.Millisecond
	stage2SpeedTimeout     = 4500 * time.Millisecond
	stage2DownloadBytes    = 1500000 // ~1.5 MB quick throughput probe
	speedTestHost          = "speed.cloudflare.com"
	onlineFetchMaxBytes    = 2 << 20
)

// Official Cloudflare Anycast IPv4 ranges (https://www.cloudflare.com/ips-v4), prioritized for high-quality edge pools.
var officialCFIPv4CIDRs = []string{
	"104.16.0.0/13",
	"104.24.0.0/14",
	"172.64.0.0/13",
	"162.159.0.0/16",
	"188.114.96.0/20",
	"198.41.128.0/17",
	"141.101.64.0/18",
	"108.162.192.0/18",
	"190.93.240.0/20",
}

// Official Cloudflare Anycast IPv6 ranges (https://www.cloudflare.com/ips-v6).
var officialCFIPv6CIDRs = []string{
	"2606:4700::/32",
	"2400:cb00::/32",
	"2803:f800::/32",
	"2a06:98c0::/29",
	"2c0f:f248::/32",
}

// Community public preferred domains whose A/AAAA records resolve to Cloudflare Anycast edge pools.
var builtInPublicPreferredDomains = []string{
	"cf.090227.xyz",
	"icook.hk",
	"visa.cn",
	"cloudflare.182682.xyz",
	"cdns.doon.eu.org",
	"www.visa.com.sg",
	"www.visa.com.hk",
}

var coloNameMap = map[string]string{
	"HKG": "HKG 香港",
	"NRT": "NRT 东京",
	"KIX": "KIX 大阪",
	"SIN": "SIN 新加坡",
	"TPE": "TPE 台北",
	"KHH": "KHH 高雄",
	"ICN": "ICN 首尔",
	"SJC": "SJC 圣何塞",
	"LAX": "LAX 洛杉矶",
	"SEA": "SEA 西雅图",
	"SFO": "SFO 旧金山",
	"FRA": "FRA 法兰克福",
	"LHR": "LHR 伦敦",
	"AMS": "AMS 阿姆斯特丹",
	"CDG": "CDG 巴黎",
	"ORD": "ORD 芝加哥",
	"DFW": "DFW 达拉斯",
	"EWR": "EWR 纽约",
	"SYD": "SYD 悉尼",
	"MEL": "MEL 墨尔本",
	"MNL": "MNL 马尼拉",
	"BKK": "BKK 曼谷",
}

// ColoDisplayName maps a 3-letter Cloudflare IATA airport code to a readable Chinese label.
func ColoDisplayName(colo string) string {
	code := strings.ToUpper(strings.TrimSpace(colo))
	if code == "" {
		return ""
	}
	if label, ok := coloNameMap[code]; ok {
		return label
	}
	return code
}

// BuiltInPresets returns curated optimization sources and direct preferred domain presets.
func BuiltInPresets() []contract.CFOptimizePreset {
	return []contract.CFOptimizePreset{
		{
			ID:           "official-cidr",
			Name:         "Cloudflare 官方段本地优选",
			Kind:         "official",
			Value:        "official",
			Description:  "从官方 IPv4 / IPv6 网段随机抽样并执行两阶段真实 TLS 与下载速率测速",
			SupportsIPv4: true,
			SupportsIPv6: true,
		},
		{
			ID:           "public-domains",
			Name:         "公共优选域名池实时解析复测",
			Kind:         "domains",
			Value:        strings.Join(builtInPublicPreferredDomains, ","),
			Description:  "实时解析社区公共优选域名的 IPv4 / IPv6 地址并逐一做真实握手和速率核验",
			SupportsIPv4: true,
			SupportsIPv6: true,
		},
		{
			ID:           "online-api",
			Name:         "第三方在线优选服务接口",
			Kind:         "api",
			Value:        "https://api.uouin.com/cloudflare.html",
			Description:  "支持填任意在线优选接口（纯文本 IP 列表、CSV、常见 JSON 优选服务），拉取后本地实测排序",
			SupportsIPv4: true,
			SupportsIPv6: true,
		},
		{
			ID:           "direct-cf-090227",
			Name:         "cf.090227.xyz（公共优选域名）",
			Kind:         "domain_direct",
			Value:        "cf.090227.xyz",
			Description:  "社区三网公共优选域名，可直接填进优选地址框动态跟随解析",
			SupportsIPv4: true,
			SupportsIPv6: true,
		},
		{
			ID:           "direct-icook-hk",
			Name:         "icook.hk（公共优选域名）",
			Kind:         "domain_direct",
			Value:        "icook.hk",
			Description:  "Cloudflare 托管优选域名，支持 IPv4 / IPv6 双栈解析",
			SupportsIPv4: true,
			SupportsIPv6: true,
		},
		{
			ID:           "direct-visa-cn",
			Name:         "visa.cn（公共优选域名）",
			Kind:         "domain_direct",
			Value:        "visa.cn",
			Description:  "Cloudflare 商业边缘域名，国内直连通常路由稳定",
			SupportsIPv4: true,
			SupportsIPv6: true,
		},
	}
}

type candidateSeed struct {
	Address string
	Family  string // "ipv4" | "ipv6"
	Port    int
	Source  string
}

type stage1Result struct {
	seed      candidateSeed
	latencyMs int
	colo      string
}

type stage2Result struct {
	speedMBps   float64
	sniVerified bool
}

// Optimizer runs two-stage dual-stack Cloudflare edge IP benchmarks directly over the physical network.
type Optimizer struct {
	stage1Fn   func(ctx context.Context, seed candidateSeed) (latencyMs int, colo string, err error)
	stage2Fn   func(ctx context.Context, seed candidateSeed, targetSNI string) (speedMBps float64, sniVerified bool, err error)
	fetchURLFn func(ctx context.Context, rawURL string) ([]byte, error)
	resolveFn  func(ctx context.Context, host string) ([]net.IP, error)
}

// NewOptimizer constructs an Optimizer using real direct network probes (bypassing system/env proxies).
func NewOptimizer() *Optimizer {
	o := &Optimizer{}
	o.stage1Fn = o.realStage1Probe
	o.stage2Fn = o.realStage2Probe
	o.fetchURLFn = o.realFetchURL
	o.resolveFn = o.realResolveHost
	return o
}

// Optimize executes candidate collection, Stage-1 concurrent TLS/colo filtering,
// and Stage-2 SNI verification + throughput measurement for IPv4 and/or IPv6.
func (o *Optimizer) Optimize(ctx context.Context, req contract.CFOptimizeRequest, tunWarning string) (contract.CFOptimizeResponse, error) {
	startedAt := time.Now()
	if ctx == nil {
		ctx = context.Background()
	}

	port := req.Port
	if port <= 0 || port > 65535 {
		port = DefaultPort
	}
	targetStack := contract.CFPreferredStack(strings.ToLower(strings.TrimSpace(string(req.TargetStack))))
	if targetStack == "" {
		targetStack = contract.CFStackAuto
	}
	wantV4 := targetStack == contract.CFStackAuto || targetStack == contract.CFStackIPv4
	wantV6 := targetStack == contract.CFStackAuto || targetStack == contract.CFStackIPv6

	sampleCount := req.SampleCount
	if sampleCount <= 0 {
		sampleCount = defaultSamplePerFamily
	}
	if sampleCount > 80 {
		sampleCount = 80
	}
	speedCount := req.SpeedTestCount
	if speedCount <= 0 {
		speedCount = defaultSpeedTestCount
	}
	if speedCount > 10 {
		speedCount = 10
	}

	sourceMode := strings.ToLower(strings.TrimSpace(req.SourceMode))
	if sourceMode == "" {
		sourceMode = "official"
	}

	seeds, sourceSummary, collectWarn, err := o.collectCandidates(ctx, sourceMode, req.SourceURL, req.CustomCandidates, port, wantV4, wantV6, sampleCount)
	if err != nil {
		return contract.CFOptimizeResponse{}, err
	}
	if len(seeds) == 0 {
		return contract.CFOptimizeResponse{}, errors.New("未获取到可测速的候选 IP，请检查优选源或候选列表")
	}

	// Stage 1: concurrent TLS 443 + /cdn-cgi/trace latency & colo probe
	s1Results := o.runStage1(ctx, seeds)

	var v4Passed, v6Passed []stage1Result
	for _, r := range s1Results {
		if r.seed.Family == "ipv6" {
			v6Passed = append(v6Passed, r)
		} else {
			v4Passed = append(v4Passed, r)
		}
	}
	sort.Slice(v4Passed, func(i, j int) bool { return v4Passed[i].latencyMs < v4Passed[j].latencyMs })
	sort.Slice(v6Passed, func(i, j int) bool { return v6Passed[i].latencyMs < v6Passed[j].latencyMs })

	// Stage 2: real SNI verification + controlled throughput benchmark on top finalists per family
	targetSNI := cleanHostname(req.ServerName)
	v4Candidates := o.runStage2(ctx, v4Passed, speedCount, targetSNI)
	v6Candidates := o.runStage2(ctx, v6Passed, speedCount, targetSNI)

	allCandidates := make([]contract.CFOptimizeCandidate, 0, len(v4Candidates)+len(v6Candidates))
	allCandidates = append(allCandidates, v4Candidates...)
	allCandidates = append(allCandidates, v6Candidates...)
	sort.Slice(allCandidates, func(i, j int) bool {
		if allCandidates[i].Score != allCandidates[j].Score {
			return allCandidates[i].Score > allCandidates[j].Score
		}
		return allCandidates[i].LatencyMs < allCandidates[j].LatencyMs
	})

	var bestV4, bestV6 *contract.CFOptimizeCandidate
	if len(v4Candidates) > 0 {
		cp := v4Candidates[0]
		bestV4 = &cp
	}
	if len(v6Candidates) > 0 {
		cp := v6Candidates[0]
		bestV6 = &cp
	}

	warnings := make([]string, 0, 3)
	if strings.TrimSpace(tunWarning) != "" {
		warnings = append(warnings, strings.TrimSpace(tunWarning))
	}
	if strings.TrimSpace(collectWarn) != "" {
		warnings = append(warnings, strings.TrimSpace(collectWarn))
	}
	if wantV6 && bestV6 == nil {
		warnings = append(warnings, "未测通 IPv6 候选节点（当前网络可能未分配公网 IPv6 或 IPv6 路由受限）")
	}
	if wantV4 && bestV4 == nil {
		warnings = append(warnings, "未测通 IPv4 候选节点，请更换优选源或稍后重试")
	}

	return contract.CFOptimizeResponse{
		Candidates:    allCandidates,
		BestIPv4:      bestV4,
		BestIPv6:      bestV6,
		SourceSummary: sourceSummary,
		Warning:       strings.Join(warnings, "；"),
		TestedCount:   len(seeds),
		DurationMs:    time.Since(startedAt).Milliseconds(),
	}, nil
}

func (o *Optimizer) collectCandidates(
	ctx context.Context,
	sourceMode string,
	sourceURL string,
	customRaw string,
	defaultPort int,
	wantV4 bool,
	wantV6 bool,
	samplePerFamily int,
) ([]candidateSeed, string, string, error) {
	seen := make(map[string]bool)
	seeds := make([]candidateSeed, 0, samplePerFamily*2)
	addSeed := func(addr string, port int, source string) {
		cleaned, kind := ClassifyEndpoint(addr)
		if kind != "ipv4" && kind != "ipv6" {
			return
		}
		if kind == "ipv4" && !wantV4 {
			return
		}
		if kind == "ipv6" && !wantV6 {
			return
		}
		if port <= 0 || port > 65535 {
			port = defaultPort
		}
		key := fmt.Sprintf("%s:%d", cleaned, port)
		if seen[key] {
			return
		}
		seen[key] = true
		seeds = append(seeds, candidateSeed{
			Address: cleaned,
			Family:  kind,
			Port:    port,
			Source:  source,
		})
	}

	switch sourceMode {
	case "custom":
		extracted, domains := ExtractCandidatesFromText(customRaw, defaultPort)
		for _, item := range extracted {
			addSeed(item.Address, item.Port, "自定义")
		}
		for _, dom := range domains {
			ips, err := o.resolveFn(ctx, dom)
			if err != nil {
				continue
			}
			for _, ip := range ips {
				addSeed(ip.String(), defaultPort, dom)
			}
		}
		return seeds, "自定义候选列表", "", nil

	case "domains":
		domains := builtInPublicPreferredDomains
		if trimmed := strings.TrimSpace(sourceURL); trimmed != "" {
			var customDoms []string
			for _, part := range strings.FieldsFunc(trimmed, func(r rune) bool {
				return r == ',' || r == '\n' || r == '\r' || r == ' '
			}) {
				if h := cleanHostname(part); h != "" && isLikelyDomain(h) {
					customDoms = append(customDoms, h)
				}
			}
			if len(customDoms) > 0 {
				domains = customDoms
			}
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		for _, dom := range domains {
			wg.Add(1)
			go func(host string) {
				defer wg.Done()
				resolveCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
				ips, err := o.resolveFn(resolveCtx, host)
				cancel()
				if err != nil {
					return
				}
				mu.Lock()
				for _, ip := range ips {
					addSeed(ip.String(), defaultPort, host)
				}
				mu.Unlock()
			}(dom)
		}
		wg.Wait()
		if len(seeds) == 0 {
			// Fallback to official CF ranges so user still gets a working optimization result.
			for _, ip := range SampleOfficialCFIPs(wantV4, wantV6, samplePerFamily) {
				addSeed(ip, defaultPort, "CF 官方段")
			}
			return seeds, "公共优选域名解析为空，已自动回退官方段", "公共优选域名暂未解析出可用地址，已改用官方段测速", nil
		}
		return seeds, fmt.Sprintf("公共优选域名池（%d 个候选）", len(seeds)), "", nil

	case "online":
		cleanURL := strings.TrimSpace(sourceURL)
		if cleanURL == "" {
			return nil, "", "", errors.New("请填写在线优选服务地址（URL）")
		}
		body, err := o.fetchURLFn(ctx, cleanURL)
		if err != nil {
			// Graceful fallback to built-in official ranges when remote service is unreachable.
			for _, ip := range SampleOfficialCFIPs(wantV4, wantV6, samplePerFamily) {
				addSeed(ip, defaultPort, "CF 官方段")
			}
			return seeds, "在线源不可达，已自动回退官方段", fmt.Sprintf("拉取在线优选服务失败（%v），已回退本地官方段测速", err), nil
		}
		extracted, domains := ExtractCandidatesFromPayload(body, defaultPort)
		for _, item := range extracted {
			addSeed(item.Address, item.Port, "在线优选服务")
		}
		for _, dom := range domains {
			resolveCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
			ips, resolveErr := o.resolveFn(resolveCtx, dom)
			cancel()
			if resolveErr == nil {
				for _, ip := range ips {
					addSeed(ip.String(), defaultPort, dom)
				}
			}
		}
		// Cap excessive remote lists so Stage 1 stays snappy (< 5s).
		if len(seeds) > samplePerFamily*3 {
			seeds = seeds[:samplePerFamily*3]
		}
		if len(seeds) == 0 {
			for _, ip := range SampleOfficialCFIPs(wantV4, wantV6, samplePerFamily) {
				addSeed(ip, defaultPort, "CF 官方段")
			}
			return seeds, "在线源未解析出有效 IP，已回退官方段", "在线优选接口未返回可识别的 IP 列表，已自动回退官方段测速", nil
		}
		return seeds, fmt.Sprintf("在线优选服务（%d 个候选）", len(seeds)), "", nil

	default: // "official"
		for _, ip := range SampleOfficialCFIPs(wantV4, wantV6, samplePerFamily) {
			addSeed(ip, defaultPort, "CF 官方段")
		}
		return seeds, "Cloudflare 官方网段本地优选", "", nil
	}
}

func (o *Optimizer) runStage1(ctx context.Context, seeds []candidateSeed) []stage1Result {
	ch := make(chan candidateSeed, len(seeds))
	for _, s := range seeds {
		ch <- s
	}
	close(ch)

	workers := stage1Concurrency
	if len(seeds) < workers {
		workers = len(seeds)
	}
	if workers < 1 {
		workers = 1
	}

	var mu sync.Mutex
	var passed []stage1Result
	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for seed := range ch {
				if ctx.Err() != nil {
					return
				}
				probeCtx, cancel := context.WithTimeout(ctx, stage1Timeout)
				latMs, colo, err := o.stage1Fn(probeCtx, seed)
				cancel()
				if err != nil || latMs <= 0 {
					continue
				}
				mu.Lock()
				passed = append(passed, stage1Result{
					seed:      seed,
					latencyMs: latMs,
					colo:      colo,
				})
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return passed
}

func (o *Optimizer) runStage2(ctx context.Context, sorted []stage1Result, speedCount int, targetSNI string) []contract.CFOptimizeCandidate {
	if len(sorted) == 0 {
		return nil
	}
	limit := len(sorted)
	if limit > 12 {
		limit = 12
	}
	testN := speedCount
	if testN > limit {
		testN = limit
	}

	results := make([]contract.CFOptimizeCandidate, 0, limit)
	for i := 0; i < limit; i++ {
		item := sorted[i]
		cand := contract.CFOptimizeCandidate{
			Address:   item.seed.Address,
			Family:    item.seed.Family,
			Port:      item.seed.Port,
			LatencyMs: item.latencyMs,
			Colo:      item.colo,
			ColoName:  ColoDisplayName(item.colo),
			Source:    item.seed.Source,
		}
		if i < testN && ctx.Err() == nil {
			probeCtx, cancel := context.WithTimeout(ctx, stage2SpeedTimeout)
			speed, sniOK, err := o.stage2Fn(probeCtx, item.seed, targetSNI)
			cancel()
			if err == nil {
				cand.SpeedMBps = round2(speed)
				cand.SNIVerified = sniOK
			}
		}
		cand.Score = computeCandidateScore(cand.LatencyMs, cand.SpeedMBps, cand.SNIVerified)
		results = append(results, cand)
	}

	sort.Slice(results, func(i, j int) bool {
		if results[i].Score != results[j].Score {
			return results[i].Score > results[j].Score
		}
		return results[i].LatencyMs < results[j].LatencyMs
	})
	return results
}

func computeCandidateScore(latencyMs int, speedMBps float64, sniVerified bool) float64 {
	if latencyMs <= 0 {
		return 0
	}
	// Balance real throughput (higher is better) and RTT latency (lower is better),
	// prioritizing nodes whose TLS handshake was verified against target SNI.
	latencyScore := 1000.0 / float64(latencyMs+25)
	speedScore := speedMBps * 2.4
	sniBonus := 0.0
	if sniVerified {
		sniBonus = 15.0
	}
	return round2(sniBonus + speedScore + latencyScore*4.0)
}

func (o *Optimizer) realStage1Probe(ctx context.Context, seed candidateSeed) (int, string, error) {
	network := "tcp4"
	if seed.Family == "ipv6" {
		network = "tcp6"
	}
	addr := net.JoinHostPort(seed.Address, strconv.Itoa(seed.Port))
	dialer := &net.Dialer{Timeout: stage1Timeout}

	start := time.Now()
	rawConn, err := dialer.DialContext(ctx, network, addr)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = rawConn.Close() }()

	if deadline, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(deadline)
	} else {
		_ = rawConn.SetDeadline(time.Now().Add(stage1Timeout))
	}

	tlsConn := tls.Client(rawConn, &tls.Config{
		ServerName: speedTestHost,
		MinVersion: tls.VersionTLS12,
	})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		return 0, "", err
	}
	handshakeMs := int(time.Since(start).Milliseconds())
	if handshakeMs < 1 {
		handshakeMs = 1
	}

	// Send lightweight /cdn-cgi/trace request to verify edge HTTP liveness and capture IATA colo code.
	reqLine := fmt.Sprintf("GET /cdn-cgi/trace HTTP/1.1\r\nHost: %s\r\nUser-Agent: SingTail-Optimizer/1.0\r\nConnection: close\r\n\r\n", speedTestHost)
	if _, err := io.WriteString(tlsConn, reqLine); err != nil {
		return 0, "", err
	}
	respBytes, err := io.ReadAll(io.LimitReader(tlsConn, 4096))
	if err != nil && len(respBytes) == 0 {
		return 0, "", err
	}
	text := string(respBytes)
	if !strings.Contains(text, "HTTP/1.1 200") && !strings.Contains(text, "HTTP/1.0 200") {
		return 0, "", errors.New("edge trace returned non-200")
	}
	colo := parseTraceColo(text)
	return handshakeMs, colo, nil
}

func (o *Optimizer) realStage2Probe(ctx context.Context, seed candidateSeed, targetSNI string) (float64, bool, error) {
	network := "tcp4"
	if seed.Family == "ipv6" {
		network = "tcp6"
	}
	addr := net.JoinHostPort(seed.Address, strconv.Itoa(seed.Port))

	// Step A: verify TLS handshake against the user's own domain SNI when provided.
	sniOK := true
	if targetSNI != "" {
		sniCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		sniOK = verifyTLSHandshake(sniCtx, network, addr, targetSNI)
		cancel()
	}

	// Step B: measure controlled download throughput via Cloudflare speed endpoint over direct TLS.
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
			d := &net.Dialer{Timeout: 2500 * time.Millisecond}
			return d.DialContext(dialCtx, network, addr)
		},
		TLSClientConfig: &tls.Config{
			ServerName: speedTestHost,
			MinVersion: tls.VersionTLS12,
		},
		DisableKeepAlives: true,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		Timeout:   stage2SpeedTimeout,
	}
	probeURL := fmt.Sprintf("https://%s/__down?bytes=%d", speedTestHost, stage2DownloadBytes)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return 0, sniOK, err
	}
	req.Header.Set("User-Agent", "SingTail-Optimizer/1.0")

	resp, err := client.Do(req)
	if err != nil {
		return 0, sniOK, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, sniOK, fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	readStart := time.Now()
	nBytes, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, stage2DownloadBytes*2))
	elapsed := time.Since(readStart).Seconds()
	if nBytes <= 0 || elapsed <= 0 {
		return 0, sniOK, readErr
	}
	speedMBps := (float64(nBytes) / (1024 * 1024)) / elapsed
	return speedMBps, sniOK, nil
}

func verifyTLSHandshake(ctx context.Context, network, addr, sni string) bool {
	dialer := &net.Dialer{Timeout: 2 * time.Second}
	rawConn, err := dialer.DialContext(ctx, network, addr)
	if err != nil {
		return false
	}
	defer func() { _ = rawConn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(deadline)
	}
	tlsConn := tls.Client(rawConn, &tls.Config{
		ServerName: sni,
		MinVersion: tls.VersionTLS12,
	})
	return tlsConn.HandshakeContext(ctx) == nil
}

func (o *Optimizer) realFetchURL(ctx context.Context, rawURL string) ([]byte, error) {
	transport := &http.Transport{Proxy: nil}
	client := &http.Client{
		Transport: transport,
		Timeout:   6 * time.Second,
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "SingTail-Optimizer/1.0")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, onlineFetchMaxBytes))
}

func (o *Optimizer) realResolveHost(ctx context.Context, host string) ([]net.IP, error) {
	resolver := &net.Resolver{}
	addrs, err := resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		if a.IP != nil {
			out = append(out, a.IP)
		}
	}
	return out, nil
}

// SampleOfficialCFIPs generates random candidate IPs distributed across official Cloudflare IPv4/IPv6 ranges.
func SampleOfficialCFIPs(wantV4, wantV6 bool, perFamily int) []string {
	if perFamily <= 0 {
		perFamily = defaultSamplePerFamily
	}
	out := make([]string, 0, perFamily*2)
	if wantV4 {
		out = append(out, sampleFromCIDRs(officialCFIPv4CIDRs, perFamily)...)
	}
	if wantV6 {
		out = append(out, sampleFromCIDRs(officialCFIPv6CIDRs, perFamily)...)
	}
	return out
}

func sampleFromCIDRs(cidrs []string, count int) []string {
	prefixes := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		if p, err := netip.ParsePrefix(c); err == nil {
			prefixes = append(prefixes, p.Masked())
		}
	}
	if len(prefixes) == 0 || count <= 0 {
		return nil
	}
	seen := make(map[string]bool, count)
	out := make([]string, 0, count)
	for i := 0; len(out) < count && i < count*4; i++ {
		p := prefixes[i%len(prefixes)]
		ip := randomIPInPrefix(p)
		if !ip.IsValid() {
			continue
		}
		s := ip.String()
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func randomIPInPrefix(p netip.Prefix) netip.Addr {
	addr := p.Addr()
	bits := p.Bits()
	if addr.Is4() {
		raw := addr.As4()
		base := binary.BigEndian.Uint32(raw[:])
		hostBits := 32 - bits
		if hostBits <= 0 {
			return addr
		}
		var randBuf [4]byte
		_, _ = rand.Read(randBuf[:])
		r := binary.BigEndian.Uint32(randBuf[:])
		mask := uint32((uint64(1) << hostBits) - 1)
		offset := r & mask
		// Avoid .0 and .255 on IPv4 ranges.
		if offset&0xff == 0 {
			offset |= 1
		}
		if offset&0xff == 0xff {
			offset &^= 1
		}
		var out [4]byte
		binary.BigEndian.PutUint32(out[:], base|offset)
		return netip.AddrFrom4(out)
	}

	raw := addr.As16()
	var randBuf [16]byte
	_, _ = rand.Read(randBuf[:])
	// Preserve prefix bits; populate remaining host bits with random address inside /32../29.
	byteIdx := bits / 8
	remBits := bits % 8
	if remBits > 0 && byteIdx < 16 {
		prefixMask := byte(0xff << (8 - remBits))
		raw[byteIdx] = (raw[byteIdx] & prefixMask) | (randBuf[byteIdx] & ^prefixMask)
		byteIdx++
	}
	for i := byteIdx; i < 16; i++ {
		raw[i] = randBuf[i]
	}
	// Keep lower 64-bit interface ID tidy (Cloudflare Anycast responds on ::1..::ffff within its /48 subnets).
	for i := 8; i < 14; i++ {
		raw[i] = 0
	}
	if raw[15] == 0 {
		raw[15] = 1
	}
	return netip.AddrFrom16(raw)
}

// ExtractCandidatesFromPayload parses candidate IPs/domains from JSON, CSV, HTML, or plain-text optimization feeds.
func ExtractCandidatesFromPayload(payload []byte, defaultPort int) ([]candidateSeed, []string) {
	trimmed := strings.TrimSpace(string(payload))
	if trimmed == "" {
		return nil, nil
	}

	var seeds []candidateSeed
	var domains []string
	seen := make(map[string]bool)

	appendIP := func(ipStr string, port int) {
		cleaned, kind := ClassifyEndpoint(ipStr)
		if kind != "ipv4" && kind != "ipv6" {
			return
		}
		if port <= 0 || port > 65535 {
			port = defaultPort
		}
		key := fmt.Sprintf("%s:%d", cleaned, port)
		if !seen[key] {
			seen[key] = true
			seeds = append(seeds, candidateSeed{Address: cleaned, Family: kind, Port: port})
		}
	}

	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		var generic any
		if json.Unmarshal([]byte(trimmed), &generic) == nil {
			walkJSONForIPs(generic, defaultPort, appendIP)
			if len(seeds) > 0 {
				return seeds, nil
			}
		}
	}

	textSeeds, textDomains := ExtractCandidatesFromText(trimmed, defaultPort)
	for _, s := range textSeeds {
		appendIP(s.Address, s.Port)
	}
	domains = append(domains, textDomains...)
	return seeds, domains
}

func walkJSONForIPs(v any, defaultPort int, emit func(ip string, port int)) {
	switch val := v.(type) {
	case map[string]any:
		port := defaultPort
		if p := asInt(val["port"], 0); p > 0 && p <= 65535 {
			port = p
		}
		for _, k := range []string{"ip", "address", "host", "server", "ipv4", "ipv6"} {
			if raw, ok := val[k]; ok {
				if s := strings.TrimSpace(asString(raw)); s != "" {
					emit(s, port)
				}
			}
		}
		for _, child := range val {
			walkJSONForIPs(child, port, emit)
		}
	case []any:
		for _, item := range val {
			walkJSONForIPs(item, defaultPort, emit)
		}
	case string:
		for _, s := range extractIPTokensFromLine(val, defaultPort) {
			emit(s.Address, s.Port)
		}
	}
}

// ExtractCandidatesFromText extracts candidate IPv4, IPv6, and domain tokens from plain text or CSV lines.
func ExtractCandidatesFromText(raw string, defaultPort int) ([]candidateSeed, []string) {
	var seeds []candidateSeed
	var domains []string
	seenIP := make(map[string]bool)
	seenDom := make(map[string]bool)

	scanner := bufio.NewScanner(strings.NewReader(raw))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		// Strip trailing `#label` comments like `104.16.1.1:443#HKG`
		if hashIdx := strings.IndexByte(line, '#'); hashIdx > 0 {
			line = strings.TrimSpace(line[:hashIdx])
		}
		foundInLine := extractIPTokensFromLine(line, defaultPort)
		for _, s := range foundInLine {
			key := fmt.Sprintf("%s:%d", s.Address, s.Port)
			if !seenIP[key] {
				seenIP[key] = true
				seeds = append(seeds, s)
			}
		}
		if len(foundInLine) == 0 {
			for _, field := range strings.FieldsFunc(line, func(r rune) bool {
				return r == ',' || r == ';' || r == ' ' || r == '\t'
			}) {
				cleaned, kind := ClassifyEndpoint(field)
				if kind == "domain" && isLikelyDomain(cleaned) && !seenDom[cleaned] {
					seenDom[cleaned] = true
					domains = append(domains, cleaned)
				}
			}
		}
	}
	return seeds, domains
}

func extractIPTokensFromLine(line string, defaultPort int) []candidateSeed {
	var out []candidateSeed
	tokens := strings.FieldsFunc(line, func(r rune) bool {
		return r == ' ' || r == '\t' || r == ',' || r == ';' || r == '<' || r == '>' || r == '"' || r == '\'' || r == '(' || r == ')' || r == '|'
	})
	for _, tok := range tokens {
		t := strings.TrimSpace(tok)
		if t == "" {
			continue
		}
		port := defaultPort
		// `[2606:4700::1]:443`
		if strings.HasPrefix(t, "[") {
			if h, pStr, err := net.SplitHostPort(t); err == nil {
				t = h
				if p, convErr := strconv.Atoi(pStr); convErr == nil && p > 0 && p <= 65535 {
					port = p
				}
			} else {
				t = strings.Trim(t, "[]")
			}
		} else if strings.Count(t, ":") == 1 {
			if h, pStr, err := net.SplitHostPort(t); err == nil {
				t = h
				if p, convErr := strconv.Atoi(pStr); convErr == nil && p > 0 && p <= 65535 {
					port = p
				}
			}
		}
		if ip := net.ParseIP(t); ip != nil && !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsUnspecified() && !ip.IsMulticast() {
			if v4 := ip.To4(); v4 != nil {
				out = append(out, candidateSeed{Address: v4.String(), Family: "ipv4", Port: port})
			} else {
				out = append(out, candidateSeed{Address: ip.String(), Family: "ipv6", Port: port})
			}
		}
	}
	return out
}

func parseTraceColo(body string) string {
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "colo=") {
			return strings.ToUpper(strings.TrimSpace(strings.TrimPrefix(trimmed, "colo=")))
		}
	}
	return ""
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

// ProbeDirectLatency performs a lightweight single-node TLS handshake latency probe when sing-box is stopped.
func ProbeDirectLatency(ctx context.Context, n contract.CFRelayNode, globalTransport contract.ExitTransportMode) (int, string, error) {
	resolved := ResolveTargetAddress(n, globalTransport)
	network := "tcp"
	if resolved.Family == "ipv4" {
		network = "tcp4"
	} else if resolved.Family == "ipv6" {
		network = "tcp6"
	}
	addr := net.JoinHostPort(resolved.Server, strconv.Itoa(resolved.Port))
	dialer := &net.Dialer{Timeout: 3 * time.Second}
	start := time.Now()
	rawConn, err := dialer.DialContext(ctx, network, addr)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = rawConn.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		_ = rawConn.SetDeadline(deadline)
	}
	tlsConn := tls.Client(rawConn, &tls.Config{
		ServerName:         n.ServerName,
		InsecureSkipVerify: n.Insecure,
		MinVersion:         tls.VersionTLS12,
	})
	if err := tlsConn.HandshakeContext(ctx); err != nil {
		return 0, "", err
	}
	ms := int(time.Since(start).Milliseconds())
	if ms < 1 {
		ms = 1
	}
	return ms, "", nil
}
