// Strict TypeScript mirror of internal/contract/types.go

export type RoutingMode = "rule" | "global" | "direct";
export type ExitTransportMode = "auto" | "ipv6" | "ipv4";
export type ProxyMode = "tun" | "mixed";
export type ExitSource = "tailscale" | "cf-relay";
export type CFProtocol = "vless" | "trojan";
export type CFTransport = "ws" | "httpupgrade";
export type CFPreferredStack = "auto" | "ipv4" | "ipv6";
export type CFExportFormat = "clash" | "uri" | "singbox";
export type CFExportVariant = "active" | "ipv4" | "ipv6" | "dual";
export type CFOptimizeSourceMode = "official" | "domains" | "online" | "custom";
export type RuleAction = "EXIT" | "DIRECT" | "FALLBACK_PROXY" | "REJECT";
export type RuleType =
  | "DOMAIN-SUFFIX"
  | "DOMAIN-KEYWORD"
  | "PROCESS-NAME"
  | "IP-CIDR"
  | "RULE-SET"
  | "FINAL";
export type TrafficPeriodKey = "live" | "day" | "week" | "month30" | "monthly";
export type BreakdownTab = "node" | "org";
export type TunStack = "mixed" | "system" | "gvisor";

export interface Organization {
  id: string;
  name: string;
  account: string;
  localTailscaleIp: string;
  nodeHostname?: string;
  controlUrl?: string;
  stateDir?: string;
  lastSync: string;
}

export interface ExitNode {
  id: string;
  source?: ExitSource;
  cfRelayId?: string;
  orgId: string;
  orgName: string;
  hostname: string;
  label: string;
  tailscaleIp: string;
  endpoint?: string;
  publicIp: string;
  region: string;
  relayMode: string;
  latencyMs: number;
  speedMbps?: number;
  online: boolean;
  healthy: boolean;
  ipv6Capable?: boolean;
}

export interface CFRelayNode {
  id: string;
  name: string;
  protocol: CFProtocol;
  transport: CFTransport;
  serverName: string;
  host?: string;
  port: number;
  path: string;
  uuid?: string;
  password?: string;
  fingerprint?: string;
  insecure?: boolean;
  alpn?: string[];
  preferredIpv4?: string;
  preferredIpv6?: string;
  preferredStack?: CFPreferredStack;
  optimizeSource?: string;
  enabled: boolean;
  publicIp?: string;
  colo?: string;
  latencyMs?: number;
  speedMbps?: number;
  lastOptimizedAt?: string;
}

export interface CFOptimizePreset {
  id: string;
  name: string;
  kind: "official" | "domains" | "api" | "domain_direct";
  value: string;
  description: string;
  supportsIpv4: boolean;
  supportsIpv6: boolean;
}

export interface CFOptimizeRequest {
  nodeId?: string;
  targetStack?: CFPreferredStack;
  sourceMode?: CFOptimizeSourceMode;
  sourceUrl?: string;
  customCandidates?: string;
  serverName?: string;
  port?: number;
  applyBest?: boolean;
  sampleCount?: number;
  speedTestCount?: number;
}

export interface CFOptimizeCandidate {
  address: string;
  family: "ipv4" | "ipv6";
  port: number;
  latencyMs: number;
  speedMbps: number;
  colo?: string;
  coloName?: string;
  source?: string;
  sniVerified: boolean;
  score: number;
}

export interface CFOptimizeResponse {
  candidates: CFOptimizeCandidate[];
  bestIpv4?: CFOptimizeCandidate | null;
  bestIpv6?: CFOptimizeCandidate | null;
  appliedNodeId?: string;
  sourceSummary: string;
  warning?: string;
  testedCount: number;
  durationMs: number;
  snapshot?: DashboardSnapshot | null;
}

export interface ImportCFRelaysResponse {
  imported: number;
  nodes: CFRelayNode[];
  snapshot: DashboardSnapshot;
}

export interface ExportCFRelaysRequest {
  nodeId?: string;
  format: CFExportFormat;
  variant: CFExportVariant;
}

export interface ExportCFRelaysResponse {
  format: CFExportFormat;
  variant: CFExportVariant;
  filename: string;
  content: string;
  count: number;
}

export interface OrgLoginSession {
  sessionId: string;
  state: "starting" | "auth_url" | "authenticated" | "error";
  authUrl?: string;
  error?: string;
  orgName?: string;
  nodeCount?: number;
}

export interface Rule {
  id: string;
  type: RuleType;
  payload: string;
  action: RuleAction;
  hits: number;
  enabled: boolean;
  locked: boolean;
}

export interface RuleProvider {
  id: string;
  tag: string;
  sourceName: string;
  url: string;
  entryCount: number;
  updatedAt: string;
}

export interface RunningApp {
  process: string;
  path: string;
}

export interface LiveConnection {
  id: string;
  process: string;
  host: string;
  dstIp: string;
  port: number;
  network: string;
  matchedRule: string;
  routeAction: RuleAction;
  rttMs: number;
  downKBps: number;
  totalBytes: string;
  startedAt: string;
}

export interface TrafficBreakdownItem {
  id: string;
  name: string;
  subLabel: string;
  downBytes: number;
  upBytes: number;
  totalGB: number;
  percent: number;
}

export interface TrafficReport {
  period: TrafficPeriodKey;
  label: string;
  totalDownGB: number;
  totalUpGB: number;
  totalGB: number;
  labels: string[];
  downSeries: number[];
  upSeries: number[];
  liveDownHistory: number[];
  liveUpHistory: number[];
  byNode: TrafficBreakdownItem[];
  byOrg: TrafficBreakdownItem[];
}

export interface BannerNotice {
  kind: "verifying" | "rollback";
  text: string;
}

export interface SystemSettings {
  autoStartService: boolean;
  autoVerifyIp: boolean;
  fallbackProxyEnabled: boolean;
  fallbackProxyAddr: string;
  autoUpdateRulesDays: number;
  proxyMode: ProxyMode;
  mixedPort: number;
  autoSystemProxy: boolean;
  exitTransport: ExitTransportMode;
  directIpv6Enabled: boolean;
  tunMtu: number;
  tunExcludePrivate: boolean;
  tunExcludeCn: boolean;
  tunExcludeCidrs: string[];
  tunStack: TunStack;
  sniffTimeoutMs: number;
  findProcess: boolean;
  cnDnsServer: string;
  proxyDnsServer: string;
  blockVideoP2p: boolean;
  cfOptimizeSourceUrl?: string;
}

export interface DashboardSnapshot {
  tunEnabled: boolean;
  tunPending?: boolean;
  privileged?: boolean;
  coreAvailable: boolean;
  coreVersion?: string;
  routingMode: RoutingMode;
  activeExitId: string;
  verifyingExitId?: string;
  bannerNotice?: BannerNotice | null;
  orgs: Organization[];
  cfRelays?: CFRelayNode[];
  exitNodes: ExitNode[];
  rules: Rule[];
  providers: RuleProvider[];
  connections: LiveConnection[];
  runningApps: RunningApp[];
  settings: SystemSettings;
  traffic: TrafficReport;
}

export interface SanitizedExport {
  version: string;
  exportedAt: string;
  customRules: Array<{
    type: RuleType;
    payload: string;
    action: RuleAction;
    enabled: boolean;
  }>;
  providers: Array<{
    tag: string;
    sourceName: string;
    url: string;
  }>;
  settings: SystemSettings;
}
