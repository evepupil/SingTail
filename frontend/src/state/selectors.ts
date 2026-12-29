import type {
  ExitNode,
  ExitTransportMode,
  LiveConnection,
  ProxyMode,
  Rule,
  RuleAction,
} from "../types/contract";

export type ViewId = "overview" | "rules" | "providers" | "connections" | "settings";
export type RuleFilterAction = "ALL" | RuleAction;
export type ModalKind =
  | "add-rule"
  | "pick-app"
  | "import-rules"
  | "add-org"
  | "add-provider"
  | "export-config"
  | "cf-relay-edit"
  | "cf-relay-optimize"
  | "cf-relay-export"
  | null;

export interface CmdkItem {
  kind: "出口" | "视图" | "动作";
  label: string;
  sub: string;
  cmd: string;
}

const ORG_COLORS = [
  "var(--status-cyan)",
  "var(--accent-fill)",
  "var(--status-green)",
  "var(--status-amber)",
] as const;

export function getBreakdownColor(index: number): string {
  return ORG_COLORS[index % ORG_COLORS.length] ?? "var(--accent-fill)";
}

export function formatTrafficGB(gb: number): string {
  if (!Number.isFinite(gb) || gb <= 0) {
    return "0.0 GB";
  }
  if (gb < 1) {
    const mb = gb * 1024;
    if (mb < 1) {
      const kb = mb * 1024;
      if (kb < 10) {
        return `${kb.toFixed(1)} KB`;
      }
      return `${Math.round(kb)} KB`;
    }
    return `${mb.toFixed(1)} MB`;
  }
  if (gb >= 1024) {
    return `${(gb / 1024).toFixed(2)} TB`;
  }
  return `${gb.toFixed(1)} GB`;
}

export function formatLiveRateParts(mbps: number): {
  value: string;
  unit: string;
} {
  if (!Number.isFinite(mbps) || mbps <= 0) {
    return { value: "0", unit: "KB/s" };
  }
  if (mbps < 1) {
    const kbps = mbps * 1024;
    if (kbps < 10) {
      return { value: kbps.toFixed(1), unit: "KB/s" };
    }
    return { value: String(Math.round(kbps)), unit: "KB/s" };
  }
  return {
    value: mbps >= 10 ? mbps.toFixed(1) : mbps.toFixed(2),
    unit: "MB/s",
  };
}

export function formatLiveRateText(mbps: number): string {
  const { value, unit } = formatLiveRateParts(mbps);
  return `${value} ${unit}`;
}

export function formatRateKBps(kbps: number): string {
  if (!Number.isFinite(kbps) || kbps <= 0) {
    return "—";
  }
  if (kbps >= 1000) {
    return `${(kbps / 1024).toFixed(1)} MB/s`;
  }
  return `${Math.round(kbps)} KB/s`;
}

export function getActiveExit(
  exitNodes: readonly ExitNode[],
  activeExitId: string,
): ExitNode | undefined {
  return exitNodes.find((n) => n.id === activeExitId) ?? exitNodes[0];
}

export function getExitIpDisplay(exitNode: ExitNode | undefined): {
  ipText: string;
  badgeText: string;
  badgeClass: string;
} {
  if (!exitNode) {
    return {
      ipText: "—",
      badgeText: "离线",
      badgeClass: "tag-sharp tag-red",
    };
  }
  const publicIp = exitNode.publicIp.trim();
  const hasPublicIp = publicIp !== "" && publicIp !== "-";
  if (!hasPublicIp) {
    return {
      ipText: exitNode.endpoint?.trim() || exitNode.tailscaleIp.trim() || "—",
      badgeText: "待探测",
      badgeClass: "tag-sharp tag-amber",
    };
  }
  if (!exitNode.online) {
    return {
      ipText: publicIp,
      badgeText: "离线",
      badgeClass: "tag-sharp tag-red",
    };
  }
  return {
    ipText: publicIp,
    badgeText: "已连通",
    badgeClass: "tag-sharp tag-green",
  };
}

export function getExitRelayDisplay(
  node: Pick<ExitNode, "relayMode" | "ipv6Capable" | "source">,
  exitTransport: ExitTransportMode = "auto",
): { text: string; isRelay: boolean } {
  const rawMode = node.relayMode.trim();
  if (node.source === "cf-relay" || rawMode.startsWith("CF")) {
    return { text: rawMode || "CF 中转", isRelay: false };
  }
  const isBaseRelay = rawMode === "中继";

  if (exitTransport === "ipv6") {
    if (!node.ipv6Capable || isBaseRelay) {
      return { text: "IPv6 中继", isRelay: true };
    }
    return { text: "IPv6 直连", isRelay: false };
  }

  if (exitTransport === "ipv4") {
    if (isBaseRelay) {
      return { text: "中继", isRelay: true };
    }
    return { text: "IPv4 直连", isRelay: false };
  }

  if (isBaseRelay) {
    return { text: "中继", isRelay: true };
  }
  if (rawMode === "IPv6 直连") {
    return { text: "IPv6 直连", isRelay: false };
  }
  if (node.ipv6Capable) {
    return { text: "双栈 · 直连", isRelay: false };
  }
  return { text: rawMode || "直连", isRelay: false };
}

export function filterExitNodesByOrg(
  exitNodes: readonly ExitNode[],
  orgFilter: string,
): ExitNode[] {
  if (orgFilter === "all") {
    return [...exitNodes];
  }
  return exitNodes.filter((n) => n.orgId === orgFilter);
}

export function filterRules(
  rules: readonly Rule[],
  actionFilter: RuleFilterAction,
  query: string,
): Rule[] {
  const q = query.trim().toLowerCase();
  return rules.filter((r) => {
    if (actionFilter !== "ALL" && r.action !== actionFilter) {
      return false;
    }
    if (!q) {
      return true;
    }
    return (
      r.payload.toLowerCase().includes(q) ||
      r.type.toLowerCase().includes(q)
    );
  });
}

export function countRulesByAction(
  rules: readonly Rule[],
): Record<RuleFilterAction, number> {
  const counts: Record<RuleFilterAction, number> = {
    ALL: rules.length,
    EXIT: 0,
    DIRECT: 0,
    FALLBACK_PROXY: 0,
    REJECT: 0,
  };
  for (const r of rules) {
    counts[r.action] += 1;
  }
  return counts;
}

export function canMoveRule(
  rules: readonly Rule[],
  ruleId: string,
  direction: -1 | 1,
): boolean {
  const idx = rules.findIndex((r) => r.id === ruleId);
  if (idx < 0) {
    return false;
  }
  const current = rules[idx];
  if (!current || current.locked) {
    return false;
  }
  const target = rules[idx + direction];
  if (!target || target.locked) {
    return false;
  }
  return true;
}

export function filterConnections(
  connections: readonly LiveConnection[],
  actionFilter: RuleFilterAction,
  query: string,
): LiveConnection[] {
  const q = query.trim().toLowerCase();
  return connections.filter((c) => {
    if (actionFilter !== "ALL" && c.routeAction !== actionFilter) {
      return false;
    }
    if (!q) {
      return true;
    }
    return (
      c.process.toLowerCase().includes(q) ||
      c.host.toLowerCase().includes(q) ||
      c.dstIp.toLowerCase().includes(q)
    );
  });
}

export function getLatencyMeta(
  ms: number,
  healthy = true,
): { text: string; tagClass: string } {
  if (!healthy) {
    return { text: "超时", tagClass: "tag-sharp tag-red" };
  }
  if (ms <= 0) {
    return { text: "待测速", tagClass: "tag-sharp" };
  }
  if (ms <= 70) {
    return { text: `${ms} ms`, tagClass: "tag-sharp tag-green" };
  }
  if (ms <= 165) {
    return { text: `${ms} ms`, tagClass: "tag-sharp tag-lime-outline" };
  }
  return { text: `${ms} ms`, tagClass: "tag-sharp tag-amber" };
}

export function getActionMeta(
  action: RuleAction,
  exitLabel = "出口",
): { text: string; tagClass: string } {
  switch (action) {
    case "EXIT":
      return { text: `↗ ${exitLabel}`, tagClass: "tag-sharp tag-lime-outline" };
    case "DIRECT":
      return { text: "→ 直连", tagClass: "tag-sharp tag-green" };
    case "FALLBACK_PROXY":
      return { text: "⇄ 本地代理", tagClass: "tag-sharp tag-cyan" };
    case "REJECT":
      return { text: "✕ 拦截", tagClass: "tag-sharp tag-red" };
  }
}

export function buildCmdkItems(
  exitNodes: readonly ExitNode[],
  query: string,
): CmdkItem[] {
  const q = query.trim().toLowerCase();
  const items: CmdkItem[] = [
    ...exitNodes
      .filter((n) => n.healthy)
      .map((n) => {
        const displayIp =
          n.publicIp && n.publicIp !== "-"
            ? n.publicIp
            : n.endpoint || n.tailscaleIp;
        return {
          kind: "出口" as const,
          label: displayIp ? `${n.label} (${displayIp})` : n.label,
          sub: n.orgName,
          cmd: `exit:${n.id}`,
        };
      }),
    { kind: "视图", label: "总览与出口", sub: "", cmd: "view:overview" },
    { kind: "视图", label: "分流规则", sub: "", cmd: "view:rules" },
    { kind: "视图", label: "规则集", sub: "", cmd: "view:providers" },
    { kind: "视图", label: "实时连接", sub: "", cmd: "view:connections" },
    { kind: "视图", label: "设置", sub: "", cmd: "view:settings" },
    { kind: "动作", label: "添加 CF 中转节点", sub: "VLESS / Trojan / Clash 导入", cmd: "modal:cf-relay-edit" },
    { kind: "动作", label: "CF 优选 IP 测速", sub: "IPv4 / IPv6 双栈优选", cmd: "modal:cf-relay-optimize" },
    { kind: "动作", label: "新建规则", sub: "", cmd: "modal:add-rule" },
    { kind: "动作", label: "导入规则文件", sub: "", cmd: "modal:import-rules" },
  ];

  if (!q) {
    return items;
  }
  return items.filter(
    (it) =>
      it.label.toLowerCase().includes(q) ||
      it.sub.toLowerCase().includes(q),
  );
}

export type TunPendingAction = "enabling" | "disabling" | null;

export function getTunStatusDisplay(
  tunEnabled: boolean,
  tunPending: boolean | undefined,
  localPending: TunPendingAction,
  proxyMode: ProxyMode = "tun",
): {
  label: string;
  dotClass: string;
  pending: boolean;
} {
  if (localPending === "enabling" || (!tunEnabled && tunPending)) {
    return {
      label: "正在开启…",
      dotClass: "status-dot is-amber is-pending",
      pending: true,
    };
  }
  if (localPending === "disabling" || (tunEnabled && tunPending)) {
    return {
      label: "正在关闭…",
      dotClass: "status-dot is-amber is-pending",
      pending: true,
    };
  }
  if (tunEnabled) {
    return {
      label: proxyMode === "mixed" ? "混合代理已开启" : "TUN 已开启",
      dotClass: "status-dot is-on",
      pending: false,
    };
  }
  return {
    label: "已关闭",
    dotClass: "status-dot",
    pending: false,
  };
}
