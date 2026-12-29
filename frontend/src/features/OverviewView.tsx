import { useState } from "react";
import { TrafficCanvas } from "../components/TrafficCanvas";
import { EXIT_TRANSPORT_OPTIONS } from "../state/networkSettings";
import {
  type BreakdownTab,
  type CFRelayNode,
  type ExitNode,
  type ExitTransportMode,
  type Organization,
  type ProxyMode,
  type TrafficPeriodKey,
  type TrafficReport,
} from "../types/contract";
import {
  filterExitNodesByOrg,
  formatLiveRateParts,
  formatLiveRateText,
  formatTrafficGB,
  getActiveExit,
  getBreakdownColor,
  getExitIpDisplay,
  getExitRelayDisplay,
  getLatencyMeta,
  type ModalKind,
} from "../state/selectors";

interface OverviewViewProps {
  theme: "dark" | "light";
  tunEnabled: boolean;
  proxyMode: ProxyMode;
  privileged: boolean;
  coreAvailable: boolean;
  activeExitId: string;
  verifyingExitId?: string;
  bannerNotice?: { kind: "verifying" | "rollback"; text: string } | null;
  orgs: readonly Organization[];
  cfRelays: readonly CFRelayNode[];
  exitNodes: readonly ExitNode[];
  connectionsCount: number;
  traffic: TrafficReport;
  trafficPeriod: TrafficPeriodKey;
  exitTransport: ExitTransportMode;
  savingSettings: boolean;
  pinging: boolean;
  onChangePeriod: (period: TrafficPeriodKey) => void;
  onChangeExitTransport: (mode: ExitTransportMode) => void;
  onSwitchExit: (exitId: string) => void;
  onPingNodes: () => void;
  onElevatePrivilege: () => void;
  onDismissBanner: () => void;
  onOpenModal: (
    modal: Exclude<ModalKind, null>,
    opts?: { nodeId?: string | null; importTab?: boolean },
  ) => void;
}

const PERIOD_TABS: ReadonlyArray<{ id: TrafficPeriodKey; label: string }> = [
  { id: "live", label: "实时" },
  { id: "day", label: "今日" },
  { id: "week", label: "近 7 天" },
  { id: "month30", label: "近 30 天" },
  { id: "monthly", label: "按月" },
];

export function OverviewView({
  theme,
  tunEnabled,
  proxyMode,
  privileged,
  coreAvailable,
  activeExitId,
  verifyingExitId,
  bannerNotice,
  orgs,
  cfRelays,
  exitNodes,
  connectionsCount,
  traffic,
  trafficPeriod,
  exitTransport,
  savingSettings,
  pinging,
  onChangePeriod,
  onChangeExitTransport,
  onSwitchExit,
  onPingNodes,
  onElevatePrivilege,
  onDismissBanner,
  onOpenModal,
}: OverviewViewProps) {
  const [breakdownTab, setBreakdownTab] = useState<BreakdownTab>("node");
  const [selectedOrgFilter, setSelectedOrgFilter] = useState<string>("all");

  const activeExit = getActiveExit(exitNodes, activeExitId);
  const exitIpMeta = getExitIpDisplay(activeExit);
  const downNow = tunEnabled ? (traffic.liveDownHistory.at(-1) ?? 0) : 0;
  const upNow = tunEnabled ? (traffic.liveUpHistory.at(-1) ?? 0) : 0;
  const downRate = formatLiveRateParts(downNow);
  const upRateText = formatLiveRateText(upNow);
  const totalPeriodGB =
    traffic.totalGB > 0 ? traffic.totalGB : traffic.totalDownGB + traffic.totalUpGB;

  const orgStats = [...traffic.byOrg]
    .sort((a, b) => b.totalGB - a.totalGB)
    .map((item, idx) => ({
      ...item,
      color: getBreakdownColor(idx),
    }));

  const nodeStats = [...traffic.byNode].sort((a, b) => b.totalGB - a.totalGB);
  const hasCFRelays = cfRelays.length > 0;
  const effectiveOrgFilter =
    selectedOrgFilter === "all" ||
    (selectedOrgFilter === "cf-relay" && hasCFRelays) ||
    orgs.some((o) => o.id === selectedOrgFilter)
      ? selectedOrgFilter
      : "all";
  const filteredNodes = filterExitNodesByOrg(exitNodes, effectiveOrgFilter);

  return (
    <>
      <div className="view-topbar">
        <h1 className="view-title">总览与出口</h1>
        <div className="view-actions">
          <button
            type="button"
            className="btn-hairline"
            disabled={pinging}
            data-testid="btn-ping-nodes"
            onClick={onPingNodes}
          >
            <svg
              width="12"
              height="12"
              viewBox="0 0 16 16"
              fill="none"
              stroke="currentColor"
              strokeWidth="1.6"
              aria-hidden="true"
            >
              <path d="M13.5 8a5.5 5.5 0 1 1-1.6-3.9M13.5 2.5v3h-3" />
            </svg>
            <span>{pinging ? "测速中…" : "测速"}</span>
          </button>
          <button
            type="button"
            className="btn-hairline"
            data-testid="btn-add-cf-relay"
            onClick={() => onOpenModal("cf-relay-edit", { nodeId: null })}
          >
            + CF 中转
          </button>
          <button
            type="button"
            className="btn-lime"
            data-testid="btn-add-org"
            onClick={() => onOpenModal("add-org")}
          >
            + 挂载组织
          </button>
        </div>
      </div>

      <div className="view-scroll">
        {!coreAvailable && (
          <div
            className="inline-banner is-verifying"
            role="status"
            data-testid="banner-missing-core"
          >
            <span>未检测到 sing-box 内核，代理与分流暂不可用</span>
          </div>
        )}

        {coreAvailable && !privileged && (proxyMode === "tun" || (orgs.length > 0 && exitTransport !== "auto")) && (
          <div
            className="inline-banner is-rollback"
            role="status"
            data-testid="banner-need-privilege"
          >
            <span>当前未授权系统服务权限，开启 TUN 需先完成一次管理员授权</span>
            <button
              type="button"
              className="btn-lime btn-sm"
              onClick={onElevatePrivilege}
            >
              授权后台服务
            </button>
          </div>
        )}

        {bannerNotice && (
          <div className={`inline-banner is-${bannerNotice.kind}`} role="status">
            <span>{bannerNotice.text}</span>
            <button
              type="button"
              className="btn-hairline btn-sm"
              onClick={onDismissBanner}
            >
              关闭
            </button>
          </div>
        )}

        <section className="bento-strip" aria-label="核心状态">
          <div className="bento-cell is-striped">
            <div className="eyebrow-mono">当前出口</div>
            <div
              className="metric-value truncate"
              style={{ fontSize: 17, fontFamily: "var(--font-sans)" }}
            >
              {activeExit?.label ?? "未选择"}
            </div>
            <div className="metric-sub">
              <span className="font-mono-ui truncate">
                {activeExit?.orgName ?? "—"}
              </span>
              <span className="tag-sharp tag-lime-outline">
                {activeExit ? `${activeExit.latencyMs} ms` : "—"}
              </span>
            </div>
          </div>

          <div className="bento-cell">
            <div className="eyebrow-mono">出口公网 IP</div>
            <div className="metric-value selectable-text" id="metric-public-ip">
              {exitIpMeta.ipText}
            </div>
            <div className="metric-sub">
              <span className="truncate">{activeExit?.region || "—"}</span>
              <span className={exitIpMeta.badgeClass}>
                {exitIpMeta.badgeText}
              </span>
            </div>
          </div>

          <div className="bento-cell">
            <div className="eyebrow-mono">实时速率</div>
            <div className="metric-value">
              <span id="live-down-val" style={{ color: "var(--accent-text)" }}>
                ↓ {downRate.value}
              </span>{" "}
              <span
                style={{
                  fontSize: "12.5px",
                  color: "var(--text-subtle)",
                  fontWeight: 500,
                }}
              >
                {downRate.unit}
              </span>
            </div>
            <div className="metric-sub font-mono-ui">
              <span id="live-up-val" style={{ color: "var(--status-cyan)" }}>
                ↑ {upRateText}
              </span>
              <span>连接 {connectionsCount}</span>
            </div>
          </div>
        </section>

        <section className="analytics-split" aria-label="流量统计与分布">
          <div className="analytics-pane">
            <div className="analytics-head">
              <div className="seg-tabs" role="tablist" aria-label="时间粒度">
                {PERIOD_TABS.map((t) => (
                  <button
                    key={t.id}
                    type="button"
                    className={`seg-tab ${trafficPeriod === t.id ? "is-active" : ""}`}
                    data-testid={`period-${t.id}`}
                    onClick={() => onChangePeriod(t.id)}
                  >
                    {t.label}
                  </button>
                ))}
              </div>
              <div
                className="font-mono-ui"
                style={{
                  fontSize: 12,
                  display: "flex",
                  alignItems: "center",
                  gap: 12,
                }}
              >
                <span>
                  总计{" "}
                  <strong style={{ color: "var(--text-primary)", fontSize: 14 }}>
                    {formatTrafficGB(totalPeriodGB)}
                  </strong>
                </span>
                <span style={{ color: "var(--accent-text)" }}>
                  ↓ {formatTrafficGB(traffic.totalDownGB)}
                </span>
                <span style={{ color: "var(--status-cyan)" }}>
                  ↑ {formatTrafficGB(traffic.totalUpGB)}
                </span>
              </div>
            </div>

            <TrafficCanvas traffic={traffic} theme={theme} />
          </div>

          <div className="analytics-pane">
            <div className="analytics-head">
              <span className="eyebrow-mono">流量分布 ({traffic.label})</span>
              <div className="seg-tabs" role="tablist" aria-label="分布维度">
                <button
                  type="button"
                  className={`seg-tab ${breakdownTab === "node" ? "is-active" : ""}`}
                  data-testid="breakdown-node"
                  onClick={() => setBreakdownTab("node")}
                >
                  按节点
                </button>
                <button
                  type="button"
                  className={`seg-tab ${breakdownTab === "org" ? "is-active" : ""}`}
                  data-testid="breakdown-org"
                  onClick={() => setBreakdownTab("org")}
                >
                  按组织
                </button>
              </div>
            </div>

            <div style={{ display: "flex", flexDirection: "column", gap: 6 }}>
              <div className="org-stacked-bar">
                {orgStats.map((o) => (
                  <div
                    key={o.id}
                    style={{ width: `${o.percent}%`, background: o.color }}
                    title={`${o.name}: ${formatTrafficGB(o.totalGB)}`}
                  />
                ))}
              </div>
              <div className="org-legend-row">
                {orgStats.map((o) => (
                  <span
                    key={o.id}
                    className="truncate"
                    style={{ display: "inline-flex", alignItems: "center", gap: 5 }}
                  >
                    <i
                      style={{
                        display: "inline-block",
                        width: 7,
                        height: 7,
                        background: o.color,
                      }}
                    />
                    <span style={{ color: "var(--text-muted)" }}>{o.name}</span>
                    <strong style={{ color: "var(--text-primary)", fontWeight: 600 }}>
                      {o.percent.toFixed(0)}%
                    </strong>
                  </span>
                ))}
              </div>
            </div>

            <div className="dist-list">
              {breakdownTab === "org"
                ? orgStats.map((o) => (
                    <div key={o.id} className="dist-item">
                      <div className="dist-item-top">
                        <span
                          className="truncate"
                          style={{ fontWeight: 500, color: "var(--text-primary)" }}
                        >
                          {o.name}
                        </span>
                        <span
                          className="font-mono-ui"
                          style={{ color: "var(--text-body)" }}
                        >
                          {formatTrafficGB(o.totalGB)}{" "}
                          <span style={{ color: "var(--text-subtle)" }}>
                            ({o.percent.toFixed(1)}%)
                          </span>
                        </span>
                      </div>
                      <div className="dist-bar-track">
                        <div
                          className="dist-bar-fill"
                          style={{
                            width: `${o.totalGB > 0 ? Math.max(2, o.percent) : 0}%`,
                            background: o.color,
                          }}
                        />
                      </div>
                    </div>
                  ))
                : nodeStats.map((n) => (
                    <div key={n.id} className="dist-item">
                      <div className="dist-item-top">
                        <div
                          style={{
                            display: "flex",
                            alignItems: "center",
                            gap: 6,
                            minWidth: 0,
                          }}
                        >
                          <span
                            className="truncate"
                            style={{ color: "var(--text-primary)" }}
                          >
                            {n.name}
                          </span>
                          {n.subLabel && (
                            <span
                              className="tag-sharp"
                              style={{ height: 17, fontSize: 10 }}
                            >
                              {n.subLabel}
                            </span>
                          )}
                        </div>
                        <span
                          className="font-mono-ui"
                          style={{ flexShrink: 0, color: "var(--text-body)" }}
                        >
                          {formatTrafficGB(n.totalGB)}{" "}
                          <span style={{ color: "var(--text-subtle)" }}>
                            ({n.percent.toFixed(1)}%)
                          </span>
                        </span>
                      </div>
                      <div className="dist-bar-track">
                        <div
                          className="dist-bar-fill"
                          style={{
                            width: `${n.totalGB > 0 ? Math.max(2, n.percent) : 0}%`,
                          }}
                        />
                      </div>
                    </div>
                  ))}
            </div>
          </div>
        </section>

        {orgs.length === 0 && !hasCFRelays ? (
          <section
            className="empty-box"
            aria-label="出口节点"
            data-testid="empty-orgs-guide"
          >
            <div
              style={{
                fontSize: 15,
                fontWeight: 600,
                color: "var(--text-primary)",
              }}
            >
              尚未配置出口节点
            </div>
            <div style={{ fontSize: 12.5, color: "var(--text-muted)" }}>
              挂载 Tailscale 组织或添加内置 CF 中转（支持双栈优选与 Clash 互通）即可使用
            </div>
            <div style={{ display: "flex", alignItems: "center", gap: 8, flexWrap: "wrap" }}>
              <button
                type="button"
                className="btn-lime"
                data-testid="btn-empty-add-org"
                onClick={() => onOpenModal("add-org")}
              >
                + 挂载 Tailscale 组织
              </button>
              <button
                type="button"
                className="btn-hairline"
                data-testid="btn-empty-add-cf"
                onClick={() => onOpenModal("cf-relay-edit", { nodeId: null })}
              >
                + 添加 CF 中转
              </button>
            </div>
          </section>
        ) : (
          <>
            <div className="section-bar">
              <div className="seg-tabs" role="tablist" aria-label="组织筛选">
                <button
                  type="button"
                  className={`seg-tab ${effectiveOrgFilter === "all" ? "is-active" : ""}`}
                  onClick={() => setSelectedOrgFilter("all")}
                >
                  全部 ({exitNodes.length})
                </button>
                {hasCFRelays && (
                  <button
                    type="button"
                    className={`seg-tab ${effectiveOrgFilter === "cf-relay" ? "is-active" : ""}`}
                    data-testid="filter-cf-relay"
                    onClick={() => setSelectedOrgFilter("cf-relay")}
                  >
                    CF 中转 ({cfRelays.length})
                  </button>
                )}
                {orgs.map((org) => {
                  const count = exitNodes.filter((n) => n.orgId === org.id).length;
                  return (
                    <button
                      key={org.id}
                      type="button"
                      className={`seg-tab ${effectiveOrgFilter === org.id ? "is-active" : ""}`}
                      onClick={() => setSelectedOrgFilter(org.id)}
                    >
                      {org.name} ({count})
                    </button>
                  );
                })}
              </div>

              <div className="seg-tabs" role="group" aria-label="出口传输协议">
                {EXIT_TRANSPORT_OPTIONS.map((opt) => (
                  <button
                    key={opt.value}
                    type="button"
                    disabled={savingSettings}
                    className={`seg-tab ${exitTransport === opt.value ? "is-active" : ""}`}
                    data-testid={`overview-transport-${opt.value}`}
                    onClick={() => onChangeExitTransport(opt.value)}
                  >
                    {opt.label}
                  </button>
                ))}
              </div>
            </div>

            {filteredNodes.length === 0 ? (
              <div className="empty-box" data-testid="empty-exits-box">
                <div>暂无可用出口节点</div>
              </div>
            ) : (
              <section className="exit-grid" aria-label="出口节点">
                {filteredNodes.map((node) => {
                  const isSelected = node.id === activeExitId;
                  const isVerifying = node.id === verifyingExitId;
                  const isCF = node.source === "cf-relay";
                  const latency = getLatencyMeta(node.latencyMs, node.healthy);
                  const relayMeta = getExitRelayDisplay(node, exitTransport);
                  const nodeDisplayIp =
                    node.publicIp && node.publicIp !== "-"
                      ? node.publicIp
                      : node.endpoint || node.tailscaleIp || "待探测";
                  return (
                    <div
                      key={node.id}
                      role="button"
                      tabIndex={0}
                      className={`exit-card ${isSelected ? "is-selected" : ""} ${!node.online ? "is-offline" : ""}`}
                      data-testid={`exit-card-${node.id}`}
                      onClick={() => onSwitchExit(node.id)}
                      onKeyDown={(e) => {
                        if (e.key === "Enter" || e.key === " ") {
                          e.preventDefault();
                          onSwitchExit(node.id);
                        }
                      }}
                    >
                      <div className="exit-card-head">
                        <div className="exit-node-title">
                          <span
                            className={`status-dot ${isSelected ? "is-on" : node.healthy ? "is-green" : "is-amber"}`}
                          />
                          <span className="truncate">{node.label}</span>
                        </div>
                        <div
                          style={{
                            display: "flex",
                            alignItems: "center",
                            gap: 4,
                            flexShrink: 0,
                          }}
                        >
                          {isVerifying ? (
                            <span className="tag-sharp tag-amber">核验中</span>
                          ) : isSelected ? (
                            <span className="tag-sharp tag-lime">当前</span>
                          ) : null}
                          <span className={latency.tagClass}>{latency.text}</span>
                        </div>
                      </div>

                      <div
                        style={{
                          display: "flex",
                          alignItems: "center",
                          justifyContent: "space-between",
                          gap: 8,
                          paddingTop: 8,
                          borderTop: "1px solid var(--border-hairline)",
                          fontFamily: "var(--font-mono)",
                          fontSize: "11.5px",
                          color: "var(--text-muted)",
                        }}
                      >
                        <span className="truncate" title={nodeDisplayIp}>
                          {node.orgName} ·{" "}
                          <strong style={{ color: "var(--text-primary)", fontWeight: 500 }}>
                            {nodeDisplayIp}
                          </strong>
                        </span>
                        <span
                          style={{
                            color: isCF
                              ? "var(--status-cyan)"
                              : relayMeta.isRelay
                                ? "var(--status-amber)"
                                : "var(--status-green)",
                            flexShrink: 0,
                          }}
                        >
                          {relayMeta.text}
                        </span>
                      </div>

                      {isCF && (
                        <div
                          className="cf-card-actions"
                          onClick={(e) => e.stopPropagation()}
                        >
                          <span
                            className="font-mono-ui truncate"
                            style={{ fontSize: 11, color: "var(--text-subtle)" }}
                            title={node.endpoint || node.hostname}
                          >
                            {node.region}
                            {node.speedMbps && node.speedMbps > 0
                              ? ` · ${node.speedMbps.toFixed(1)} MB/s`
                              : ""}
                          </span>
                          <div style={{ display: "flex", gap: 4, flexShrink: 0 }}>
                            <button
                              type="button"
                              className="btn-hairline btn-sm"
                              onClick={() =>
                                onOpenModal("cf-relay-optimize", { nodeId: node.id })
                              }
                            >
                              优选
                            </button>
                            <button
                              type="button"
                              className="btn-hairline btn-sm"
                              onClick={() =>
                                onOpenModal("cf-relay-export", { nodeId: node.id })
                              }
                            >
                              导出
                            </button>
                            <button
                              type="button"
                              className="btn-hairline btn-sm"
                              onClick={() =>
                                onOpenModal("cf-relay-edit", { nodeId: node.id })
                              }
                            >
                              编辑
                            </button>
                          </div>
                        </div>
                      )}
                    </div>
                  );
                })}
              </section>
            )}
          </>
        )}
      </div>
    </>
  );
}
