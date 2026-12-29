import { useEffect, useState } from "react";
import { SharpSwitch } from "../components/SharpSwitch";
import {
  CN_DNS_PRESETS,
  DEFAULT_MIXED_PORT,
  EXIT_TRANSPORT_OPTIONS,
  PROXY_DNS_PRESETS,
  PROXY_MODE_OPTIONS,
  SNIFF_TIMEOUT_MAX,
  SNIFF_TIMEOUT_MIN,
  SNIFF_TIMEOUT_PRESETS,
  TUN_MTU_MAX,
  TUN_MTU_MIN,
  TUN_MTU_PRESETS,
  TUN_STACK_OPTIONS,
  countEnabledProcessRules,
  formatCidrList,
  formatMixedProxyAddr,
  matchDnsPresetValue,
  parseBoundedInt,
  parseCidrInput,
  parseMixedPort,
  sameStringArray,
} from "../state/networkSettings";
import type { ModalKind } from "../state/selectors";
import type {
  CFRelayNode,
  ExitNode,
  Organization,
  ProxyMode,
  Rule,
  SystemSettings,
  TunStack,
} from "../types/contract";

interface SettingsViewProps {
  orgs: readonly Organization[];
  cfRelays: readonly CFRelayNode[];
  exitNodes: readonly ExitNode[];
  rules: readonly Rule[];
  settings: SystemSettings;
  savingSettings: boolean;
  coreAvailable: boolean;
  coreVersion?: string;
  onSyncOrg: (orgId: string) => void;
  onRemoveOrg: (orgId: string) => void;
  onDeleteCFRelay: (id: string) => void;
  onUpdateSettings: (next: SystemSettings) => Promise<boolean>;
  onOpenModal: (
    modal: Exclude<ModalKind, null>,
    opts?: { nodeId?: string | null; importTab?: boolean },
  ) => void;
  onToast: (message: string, isError?: boolean) => void;
}

export function SettingsView({
  orgs,
  cfRelays,
  exitNodes,
  rules,
  settings,
  savingSettings,
  coreAvailable,
  coreVersion,
  onSyncOrg,
  onRemoveOrg,
  onDeleteCFRelay,
  onUpdateSettings,
  onOpenModal,
  onToast,
}: SettingsViewProps) {
  const [mixedPortDraft, setMixedPortDraft] = useState(
    String(settings.mixedPort || DEFAULT_MIXED_PORT),
  );
  const [proxyAddrDraft, setProxyAddrDraft] = useState(
    settings.fallbackProxyAddr,
  );
  const [mtuDraft, setMtuDraft] = useState(String(settings.tunMtu));
  const [cidrsDraft, setCidrsDraft] = useState(
    formatCidrList(settings.tunExcludeCidrs),
  );
  const [sniffDraft, setSniffDraft] = useState(String(settings.sniffTimeoutMs));
  const [cnDnsDraft, setCnDnsDraft] = useState(settings.cnDnsServer);
  const [proxyDnsDraft, setProxyDnsDraft] = useState(settings.proxyDnsServer);

  useEffect(() => {
    setMixedPortDraft(String(settings.mixedPort || DEFAULT_MIXED_PORT));
  }, [settings.mixedPort]);

  useEffect(() => {
    setProxyAddrDraft(settings.fallbackProxyAddr);
  }, [settings.fallbackProxyAddr]);

  useEffect(() => {
    setMtuDraft(String(settings.tunMtu));
  }, [settings.tunMtu]);

  useEffect(() => {
    setCidrsDraft(formatCidrList(settings.tunExcludeCidrs));
  }, [settings.tunExcludeCidrs]);

  useEffect(() => {
    setSniffDraft(String(settings.sniffTimeoutMs));
  }, [settings.sniffTimeoutMs]);

  useEffect(() => {
    setCnDnsDraft(settings.cnDnsServer);
  }, [settings.cnDnsServer]);

  useEffect(() => {
    setProxyDnsDraft(settings.proxyDnsServer);
  }, [settings.proxyDnsServer]);

  const enabledProcessRules = countEnabledProcessRules(rules);
  const activeProxyMode: ProxyMode =
    settings.proxyMode === "mixed" ? "mixed" : "tun";
  const mixedProxyAddr = formatMixedProxyAddr(settings.mixedPort);

  const applyPatch = (patch: Partial<SystemSettings>) => {
    if (savingSettings) {
      return;
    }
    void onUpdateSettings({
      ...settings,
      ...patch,
    });
  };

  const commitMixedPort = () => {
    const res = parseMixedPort(mixedPortDraft);
    const currentPort = settings.mixedPort || DEFAULT_MIXED_PORT;
    if (res.port === null) {
      onToast(res.error ?? "本地混合端口无效", true);
      setMixedPortDraft(String(currentPort));
      return;
    }
    if (res.port === currentPort) {
      setMixedPortDraft(String(currentPort));
      return;
    }
    applyPatch({ mixedPort: res.port });
  };

  const copyMixedProxyUrl = async () => {
    const url = `http://${mixedProxyAddr}`;
    try {
      await navigator.clipboard?.writeText(url);
      onToast(`已复制 ${url}`);
    } catch {
      onToast("复制失败", true);
    }
  };

  const commitProxyAddr = () => {
    const trimmed = proxyAddrDraft.trim();
    if (!trimmed || trimmed === settings.fallbackProxyAddr) {
      setProxyAddrDraft(settings.fallbackProxyAddr);
      return;
    }
    applyPatch({ fallbackProxyAddr: trimmed });
  };

  const commitMtu = () => {
    const parsed = parseBoundedInt(mtuDraft, TUN_MTU_MIN, TUN_MTU_MAX);
    if (parsed === null) {
      onToast(`分片上限须为 ${TUN_MTU_MIN}～${TUN_MTU_MAX} 的整数`, true);
      setMtuDraft(String(settings.tunMtu));
      return;
    }
    if (parsed === settings.tunMtu) {
      setMtuDraft(String(settings.tunMtu));
      return;
    }
    applyPatch({ tunMtu: parsed });
  };

  const commitCidrs = () => {
    const parsed = parseCidrInput(cidrsDraft);
    if (sameStringArray(parsed, settings.tunExcludeCidrs)) {
      setCidrsDraft(formatCidrList(settings.tunExcludeCidrs));
      return;
    }
    void onUpdateSettings({
      ...settings,
      tunExcludeCidrs: parsed,
    });
  };

  const commitSniffTimeout = () => {
    const parsed = parseBoundedInt(
      sniffDraft,
      SNIFF_TIMEOUT_MIN,
      SNIFF_TIMEOUT_MAX,
    );
    if (parsed === null) {
      onToast(
        `嗅探超时须为 ${SNIFF_TIMEOUT_MIN}～${SNIFF_TIMEOUT_MAX} 毫秒的整数`,
        true,
      );
      setSniffDraft(String(settings.sniffTimeoutMs));
      return;
    }
    if (parsed === settings.sniffTimeoutMs) {
      setSniffDraft(String(settings.sniffTimeoutMs));
      return;
    }
    applyPatch({ sniffTimeoutMs: parsed });
  };

  const commitCnDns = () => {
    const trimmed = cnDnsDraft.trim();
    if (!trimmed || trimmed === settings.cnDnsServer) {
      setCnDnsDraft(settings.cnDnsServer);
      return;
    }
    void onUpdateSettings({
      ...settings,
      cnDnsServer: trimmed,
    });
  };

  const commitProxyDns = () => {
    const trimmed = proxyDnsDraft.trim();
    if (!trimmed || trimmed === settings.proxyDnsServer) {
      setProxyDnsDraft(settings.proxyDnsServer);
      return;
    }
    void onUpdateSettings({
      ...settings,
      proxyDnsServer: trimmed,
    });
  };

  const cnDnsPresetValue = matchDnsPresetValue(cnDnsDraft, CN_DNS_PRESETS);
  const proxyDnsPresetValue = matchDnsPresetValue(
    proxyDnsDraft,
    PROXY_DNS_PRESETS,
  );

  return (
    <>
      <div className="view-topbar">
        <h1 className="view-title">设置</h1>
        <div className="view-actions">
          <button
            type="button"
            className="btn-hairline"
            data-testid="btn-export-config"
            onClick={() => onOpenModal("export-config")}
          >
            ⇩ 导出配置
          </button>
          <button
            type="button"
            className="btn-lime"
            onClick={() => onOpenModal("add-org")}
          >
            + 挂载组织
          </button>
        </div>
      </div>

      <div className="view-scroll">
        <div className="settings-stack">
          <section className="settings-block">
            <div className="settings-block-head">
              <span className="eyebrow-mono">
                Tailscale 组织 ({orgs.length})
              </span>
            </div>
            {orgs.length === 0 ? (
              <div
                className="settings-row"
                style={{ color: "var(--text-subtle)" }}
                data-testid="empty-settings-orgs"
              >
                暂无已挂载组织
              </div>
            ) : (
              orgs.map((org) => {
                const nodeCount = exitNodes.filter(
                  (n) => n.orgId === org.id,
                ).length;
                return (
                  <div key={org.id} className="settings-row">
                    <div
                      style={{
                        display: "flex",
                        alignItems: "center",
                        gap: 10,
                        minWidth: 0,
                      }}
                    >
                      <span className="status-dot is-green" />
                      <span
                        style={{ fontWeight: 600, color: "var(--text-primary)" }}
                      >
                        {org.name}
                      </span>
                      <span
                        className="font-mono-ui truncate"
                        style={{ fontSize: 12, color: "var(--text-muted)" }}
                      >
                        {org.account}
                      </span>
                      <span className="tag-sharp">{nodeCount} 节点</span>
                    </div>
                    <div
                      style={{
                        display: "flex",
                        alignItems: "center",
                        gap: 8,
                        flexShrink: 0,
                      }}
                    >
                      <span
                        className="font-mono-ui"
                        style={{ fontSize: 11, color: "var(--text-subtle)" }}
                      >
                        {org.lastSync}
                      </span>
                      <button
                        type="button"
                        className="btn-hairline btn-sm"
                        onClick={() => onSyncOrg(org.id)}
                      >
                        同步
                      </button>
                      <button
                        type="button"
                        className="btn-danger btn-sm"
                        data-testid={`btn-remove-org-${org.id}`}
                        onClick={() => onRemoveOrg(org.id)}
                      >
                        移除
                      </button>
                    </div>
                  </div>
                );
              })
            )}
          </section>

          <section className="settings-block" aria-label="CF 中转节点">
            <div className="settings-block-head">
              <span className="eyebrow-mono">
                CF 中转节点 ({cfRelays.length})
              </span>
              <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
                <button
                  type="button"
                  className="btn-hairline btn-sm"
                  data-testid="btn-settings-import-cf"
                  onClick={() =>
                    onOpenModal("cf-relay-edit", { nodeId: null, importTab: true })
                  }
                >
                  导入 Clash / 链接
                </button>
                {cfRelays.length > 0 && (
                  <button
                    type="button"
                    className="btn-hairline btn-sm"
                    data-testid="btn-settings-export-cf"
                    onClick={() =>
                      onOpenModal("cf-relay-export", { nodeId: null })
                    }
                  >
                    导出 Clash
                  </button>
                )}
                <button
                  type="button"
                  className="btn-lime btn-sm"
                  data-testid="btn-settings-add-cf"
                  onClick={() =>
                    onOpenModal("cf-relay-edit", { nodeId: null, importTab: false })
                  }
                >
                  + 添加节点
                </button>
              </div>
            </div>
            {cfRelays.length === 0 ? (
              <div
                className="settings-row"
                style={{ color: "var(--text-subtle)" }}
                data-testid="empty-settings-cf"
              >
                暂无 CF 中转节点
              </div>
            ) : (
              cfRelays.map((node) => {
                const stackSummary = [
                  node.preferredIpv4 ? `v4:${node.preferredIpv4}` : "",
                  node.preferredIpv6 ? `v6:${node.preferredIpv6}` : "",
                ]
                  .filter(Boolean)
                  .join(" · ");
                return (
                  <div key={node.id} className="settings-row">
                    <div
                      style={{
                        display: "flex",
                        alignItems: "center",
                        gap: 8,
                        minWidth: 0,
                        flexWrap: "wrap",
                      }}
                    >
                      <span
                        className={`status-dot ${node.enabled ? "is-green" : ""}`}
                      />
                      <span
                        style={{ fontWeight: 600, color: "var(--text-primary)" }}
                      >
                        {node.name}
                      </span>
                      <span className="tag-sharp tag-cyan font-mono-ui">
                        {node.protocol.toUpperCase()} ·{" "}
                        {node.transport === "httpupgrade" ? "HTTPUpgrade" : "WS"}
                      </span>
                      <span
                        className="font-mono-ui truncate"
                        style={{ fontSize: 12, color: "var(--text-muted)" }}
                        title={stackSummary || node.serverName}
                      >
                        {stackSummary || node.serverName}
                      </span>
                    </div>
                    <div
                      style={{
                        display: "flex",
                        alignItems: "center",
                        gap: 6,
                        flexShrink: 0,
                      }}
                    >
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
                      <button
                        type="button"
                        className="btn-danger btn-sm"
                        data-testid={`btn-delete-cf-${node.id}`}
                        onClick={() => onDeleteCFRelay(node.id)}
                      >
                        删除
                      </button>
                    </div>
                  </div>
                );
              })
            )}
          </section>

          <section className="settings-block" aria-label="代理模式">
            <div className="settings-block-head">
              <span className="eyebrow-mono">代理模式</span>
              {savingSettings && (
                <span className="tag-sharp tag-amber">正在生效…</span>
              )}
            </div>

            <div className="settings-row">
              <span className="settings-row-label">接入模式</span>
              <div className="settings-row-control">
                <div className="seg-tabs" role="group" aria-label="接入模式">
                  {PROXY_MODE_OPTIONS.map((opt) => (
                    <button
                      key={opt.value}
                      type="button"
                      disabled={savingSettings}
                      className={`seg-tab ${activeProxyMode === opt.value ? "is-active" : ""}`}
                      data-testid={`settings-proxy-mode-${opt.value}`}
                      onClick={() => applyPatch({ proxyMode: opt.value })}
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>
              </div>
            </div>

            <div className="settings-row">
              <div className="settings-row-label">
                <span>本地混合端口</span>
                <span className="tag-sharp font-mono-ui">HTTP / SOCKS5</span>
              </div>
              <div className="settings-row-control">
                <span
                  className="font-mono-ui"
                  style={{ fontSize: 12, color: "var(--text-muted)" }}
                >
                  127.0.0.1:
                </span>
                <input
                  type="text"
                  inputMode="numeric"
                  className="input-sharp font-mono-ui settings-input-num"
                  aria-label="本地混合端口"
                  data-testid="input-mixed-port"
                  disabled={savingSettings}
                  value={mixedPortDraft}
                  onChange={(e) => setMixedPortDraft(e.target.value)}
                  onBlur={commitMixedPort}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") {
                      e.currentTarget.blur();
                    }
                  }}
                />
                <button
                  type="button"
                  className="btn-hairline btn-sm"
                  data-testid="btn-copy-mixed-proxy"
                  onClick={() => void copyMixedProxyUrl()}
                >
                  复制地址
                </button>
              </div>
            </div>

            <div className="settings-row">
              <div className="settings-row-label">
                <span>自动接管系统代理</span>
                <span className="tag-sharp font-mono-ui">
                  {activeProxyMode === "mixed"
                    ? mixedProxyAddr
                    : "混合代理模式生效"}
                </span>
              </div>
              <SharpSwitch
                checked={settings.autoSystemProxy}
                disabled={savingSettings}
                ariaLabel="自动接管系统代理"
                testId="switch-auto-system-proxy"
                onToggle={() =>
                  applyPatch({ autoSystemProxy: !settings.autoSystemProxy })
                }
              />
            </div>

            <div className="settings-row">
              <span className="settings-row-label">出口传输协议</span>
              <div className="settings-row-control">
                <div className="seg-tabs" role="group" aria-label="出口传输协议">
                  {EXIT_TRANSPORT_OPTIONS.map((opt) => (
                    <button
                      key={opt.value}
                      type="button"
                      disabled={savingSettings}
                      className={`seg-tab ${(settings.exitTransport || "auto") === opt.value ? "is-active" : ""}`}
                      data-testid={`settings-transport-${opt.value}`}
                      onClick={() => applyPatch({ exitTransport: opt.value })}
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>
              </div>
            </div>
          </section>

          <section className="settings-block" aria-label="虚拟网卡设置">
            <div className="settings-block-head">
              <span className="eyebrow-mono">虚拟网卡（TUN）</span>
              {activeProxyMode === "mixed" && (
                <span className="tag-sharp">TUN 模式生效</span>
              )}
            </div>

            <div className="settings-row">
              <span className="settings-row-label">分片上限（MTU）</span>
              <div className="settings-row-control">
                <div className="seg-tabs" role="group" aria-label="常用 MTU">
                  {TUN_MTU_PRESETS.map((preset) => (
                    <button
                      key={preset}
                      type="button"
                      disabled={savingSettings}
                      className={`seg-tab font-mono-ui ${settings.tunMtu === preset ? "is-active" : ""}`}
                      data-testid={`mtu-preset-${preset}`}
                      onClick={() => applyPatch({ tunMtu: preset })}
                    >
                      {preset}
                    </button>
                  ))}
                </div>
                <input
                  type="text"
                  inputMode="numeric"
                  className="input-sharp font-mono-ui settings-input-num"
                  aria-label="自定义 MTU"
                  data-testid="input-tun-mtu"
                  disabled={savingSettings}
                  value={mtuDraft}
                  onChange={(e) => setMtuDraft(e.target.value)}
                  onBlur={commitMtu}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") {
                      e.currentTarget.blur();
                    }
                  }}
                />
              </div>
            </div>

            <div className="settings-row">
              <div className="settings-row-label">
                <span>自动排除私有局域网段</span>
                <span className="tag-sharp font-mono-ui">
                  192.168/16 · 10/8 · 172.16/12 · 169.254/16 · 224/4
                </span>
              </div>
              <SharpSwitch
                checked={settings.tunExcludePrivate}
                disabled={savingSettings}
                ariaLabel="自动排除私有局域网段"
                testId="switch-tun-exclude-private"
                onToggle={() =>
                  applyPatch({
                    tunExcludePrivate: !settings.tunExcludePrivate,
                  })
                }
              />
            </div>

            <div className="settings-row">
              <div className="settings-row-label">
                <span>国内 IP 绕过虚拟网卡</span>
                <span className="tag-sharp font-mono-ui">
                  geoip-cn · 规则模式生效
                </span>
              </div>
              <SharpSwitch
                checked={settings.tunExcludeCn}
                disabled={savingSettings}
                ariaLabel="国内 IP 绕过虚拟网卡"
                testId="switch-tun-exclude-cn"
                onToggle={() =>
                  applyPatch({
                    tunExcludeCn: !settings.tunExcludeCn,
                  })
                }
              />
            </div>

            <div className="settings-row settings-row-wide">
              <span className="settings-row-label">自定义绕过网段（CIDR）</span>
              <div className="settings-row-control">
                <input
                  type="text"
                  className="input-sharp font-mono-ui settings-input-cidr"
                  aria-label="自定义绕过网段"
                  data-testid="input-tun-exclude-cidrs"
                  placeholder="192.168.50.0/24, 10.20.0.0/16"
                  disabled={savingSettings}
                  value={cidrsDraft}
                  onChange={(e) => setCidrsDraft(e.target.value)}
                  onBlur={commitCidrs}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") {
                      e.currentTarget.blur();
                    }
                  }}
                />
              </div>
            </div>

            <div className="settings-row">
              <span className="settings-row-label">协议栈类型</span>
              <div className="settings-row-control">
                <div className="seg-tabs" role="group" aria-label="协议栈类型">
                  {TUN_STACK_OPTIONS.map((opt) => (
                    <button
                      key={opt.value}
                      type="button"
                      disabled={savingSettings}
                      className={`seg-tab font-mono-ui ${settings.tunStack === opt.value ? "is-active" : ""}`}
                      data-testid={`stack-${opt.value}`}
                      onClick={() =>
                        applyPatch({ tunStack: opt.value as TunStack })
                      }
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>
              </div>
            </div>
          </section>

          <section className="settings-block" aria-label="连接嗅探与匹配">
            <div className="settings-block-head">
              <span className="eyebrow-mono">连接嗅探与匹配</span>
            </div>

            <div className="settings-row">
              <span className="settings-row-label">协议嗅探超时（ms）</span>
              <div className="settings-row-control">
                <div className="seg-tabs" role="group" aria-label="嗅探超时档位">
                  {SNIFF_TIMEOUT_PRESETS.map((preset) => (
                    <button
                      key={preset.value}
                      type="button"
                      disabled={savingSettings}
                      className={`seg-tab font-mono-ui ${settings.sniffTimeoutMs === preset.value ? "is-active" : ""}`}
                      data-testid={`sniff-preset-${preset.value}`}
                      onClick={() => applyPatch({ sniffTimeoutMs: preset.value })}
                    >
                      {preset.label}
                    </button>
                  ))}
                </div>
                <input
                  type="text"
                  inputMode="numeric"
                  className="input-sharp font-mono-ui settings-input-num"
                  aria-label="自定义嗅探超时"
                  data-testid="input-sniff-timeout"
                  disabled={savingSettings}
                  value={sniffDraft}
                  onChange={(e) => setSniffDraft(e.target.value)}
                  onBlur={commitSniffTimeout}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") {
                      e.currentTarget.blur();
                    }
                  }}
                />
              </div>
            </div>

            <div className="settings-row">
              <div className="settings-row-label">
                <span>进程识别</span>
                {enabledProcessRules > 0 && (
                  <span
                    className={`tag-sharp ${settings.findProcess ? "tag-amber" : "tag-red"}`}
                    data-testid="hint-process-rules"
                  >
                    {settings.findProcess
                      ? `${enabledProcessRules} 条按进程分流规则依赖此项`
                      : `已关闭，${enabledProcessRules} 条按进程规则暂不生效`}
                  </span>
                )}
              </div>
              <SharpSwitch
                checked={settings.findProcess}
                disabled={savingSettings}
                ariaLabel="启用进程识别"
                testId="switch-find-process"
                onToggle={() => applyPatch({ findProcess: !settings.findProcess })}
              />
            </div>

            <div className="settings-row">
              <div className="settings-row-label">
                <span>屏蔽视频 P2P / PCDN 偷跑上传</span>
                <span className="tag-sharp font-mono-ui">
                  UDP 3478 / 20071 + PCDN
                </span>
              </div>
              <SharpSwitch
                checked={settings.blockVideoP2p}
                disabled={savingSettings}
                ariaLabel="屏蔽视频 P2P 与 PCDN 上传"
                testId="switch-block-video-p2p"
                onToggle={() =>
                  applyPatch({ blockVideoP2p: !settings.blockVideoP2p })
                }
              />
            </div>
          </section>

          <section className="settings-block" aria-label="域名解析设置">
            <div className="settings-block-head">
              <span className="eyebrow-mono">域名解析（DNS）</span>
            </div>

            <div className="settings-row">
              <div className="settings-row-label">
                <span>国内直连启用 IPv6</span>
                <span className="tag-sharp font-mono-ui">
                  规则/直连模式生效
                </span>
              </div>
              <SharpSwitch
                checked={settings.directIpv6Enabled}
                disabled={savingSettings}
                ariaLabel="国内直连启用 IPv6"
                testId="switch-direct-ipv6"
                onToggle={() =>
                  applyPatch({
                    directIpv6Enabled: !settings.directIpv6Enabled,
                  })
                }
              />
            </div>

            <div className="settings-row">
              <span className="settings-row-label">国内解析服务器</span>
              <div className="settings-row-control">
                <select
                  className="select-sharp"
                  aria-label="国内 DNS 预设"
                  data-testid="select-cn-dns"
                  disabled={savingSettings}
                  value={cnDnsPresetValue}
                  onChange={(e) => {
                    const val = e.target.value;
                    if (val !== "__custom__") {
                      setCnDnsDraft(val);
                      applyPatch({ cnDnsServer: val });
                    }
                  }}
                >
                  {CN_DNS_PRESETS.map((p) => (
                    <option key={p.id} value={p.value}>
                      {p.label}
                    </option>
                  ))}
                  <option value="__custom__">自定义</option>
                </select>
                <input
                  type="text"
                  className="input-sharp font-mono-ui settings-input-dns"
                  aria-label="国内解析服务器地址"
                  data-testid="input-cn-dns"
                  disabled={savingSettings}
                  value={cnDnsDraft}
                  onChange={(e) => setCnDnsDraft(e.target.value)}
                  onBlur={commitCnDns}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") {
                      e.currentTarget.blur();
                    }
                  }}
                />
              </div>
            </div>

            <div className="settings-row">
              <span className="settings-row-label">海外 / 兜底解析服务器</span>
              <div className="settings-row-control">
                <select
                  className="select-sharp"
                  aria-label="海外 DNS 预设"
                  data-testid="select-proxy-dns"
                  disabled={savingSettings}
                  value={proxyDnsPresetValue}
                  onChange={(e) => {
                    const val = e.target.value;
                    if (val !== "__custom__") {
                      setProxyDnsDraft(val);
                      applyPatch({ proxyDnsServer: val });
                    }
                  }}
                >
                  {PROXY_DNS_PRESETS.map((p) => (
                    <option key={p.id} value={p.value}>
                      {p.label}
                    </option>
                  ))}
                  <option value="__custom__">自定义</option>
                </select>
                <input
                  type="text"
                  className="input-sharp font-mono-ui settings-input-dns"
                  aria-label="海外解析服务器地址"
                  data-testid="input-proxy-dns"
                  disabled={savingSettings}
                  value={proxyDnsDraft}
                  onChange={(e) => setProxyDnsDraft(e.target.value)}
                  onBlur={commitProxyDns}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") {
                      e.currentTarget.blur();
                    }
                  }}
                />
              </div>
            </div>
          </section>

          <section className="settings-block" aria-label="常规与转发">
            <div className="settings-block-head">
              <span className="eyebrow-mono">常规与转发</span>
            </div>

            <div className="settings-row">
              <span className="settings-row-label">
                本地代理转发地址（供「本地代理」规则调用）
              </span>
              <div className="settings-row-control">
                <input
                  type="text"
                  className="input-sharp font-mono-ui"
                  style={{ width: 148 }}
                  aria-label="本地代理地址"
                  disabled={savingSettings}
                  value={proxyAddrDraft}
                  onChange={(e) => setProxyAddrDraft(e.target.value)}
                  onBlur={commitProxyAddr}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") {
                      e.currentTarget.blur();
                    }
                  }}
                />
                <SharpSwitch
                  checked={settings.fallbackProxyEnabled}
                  disabled={savingSettings}
                  ariaLabel="启用本地代理转发"
                  onToggle={() =>
                    applyPatch({
                      fallbackProxyEnabled: !settings.fallbackProxyEnabled,
                    })
                  }
                />
              </div>
            </div>

            <div className="settings-row">
              <span className="settings-row-label">开机自启</span>
              <SharpSwitch
                checked={settings.autoStartService}
                disabled={savingSettings}
                ariaLabel="开机自启"
                onToggle={() =>
                  applyPatch({ autoStartService: !settings.autoStartService })
                }
              />
            </div>

            <div className="settings-row">
              <span className="settings-row-label">切换出口核验公网 IP</span>
              <SharpSwitch
                checked={settings.autoVerifyIp}
                disabled={savingSettings}
                ariaLabel="切换出口核验公网 IP"
                onToggle={() =>
                  applyPatch({ autoVerifyIp: !settings.autoVerifyIp })
                }
              />
            </div>

            <div className="settings-row">
              <span className="settings-row-label">sing-box 内核</span>
              <span
                className={`tag-sharp ${coreAvailable ? "tag-green" : "tag-red"}`}
                data-testid="settings-core-status"
              >
                {coreAvailable ? coreVersion?.trim() || "已就绪" : "未检测到"}
              </span>
            </div>
          </section>
        </div>
      </div>
    </>
  );
}
