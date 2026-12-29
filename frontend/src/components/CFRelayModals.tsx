import {
  type ChangeEvent,
  type FormEvent,
  useEffect,
  useMemo,
  useState,
} from "react";
import { SharpSwitch } from "./SharpSwitch";
import { daemonClient } from "../services/daemonClient";
import type { ModalKind } from "../state/selectors";
import type {
  CFExportFormat,
  CFExportVariant,
  CFOptimizeCandidate,
  CFOptimizePreset,
  CFOptimizeResponse,
  CFOptimizeSourceMode,
  CFPreferredStack,
  CFProtocol,
  CFRelayNode,
  CFTransport,
  DashboardSnapshot,
} from "../types/contract";

const FINGERPRINT_OPTIONS = [
  { value: "chrome", label: "chrome" },
  { value: "edge", label: "edge" },
  { value: "firefox", label: "firefox" },
  { value: "safari", label: "safari" },
  { value: "random", label: "random" },
  { value: "none", label: "关闭 uTLS" },
] as const;

const CF_TLS_PORTS = [443, 2053, 2083, 8443] as const;

const IMPORT_PLACEHOLDER = `支持直接粘贴以下任意格式（支持批量多条）：
1. vless://... 或 trojan://... 分享链接（含 Base64 订阅）
2. Clash Verge / Mihomo YAML（proxies: 片段）
3. sing-box JSON outbound 片段`;

interface CFRelayModalsProps {
  activeModal: ModalKind;
  cfRelays: readonly CFRelayNode[];
  editingNodeId: string | null;
  initialImportTab: boolean;
  defaultOptimizeSourceUrl?: string;
  onClose: () => void;
  onOpenModal: (
    modal: Exclude<ModalKind, null>,
    opts?: { nodeId?: string | null; importTab?: boolean },
  ) => void;
  onSaveNode: (node: CFRelayNode) => Promise<boolean>;
  onImportNodes: (rawText: string) => Promise<boolean>;
  onSnapshotUpdated: (snap: DashboardSnapshot) => void;
  onToast: (message: string, isError?: boolean) => void;
}

function createEmptyDraft(): CFRelayNode {
  return {
    id: "",
    name: "",
    protocol: "vless",
    transport: "ws",
    serverName: "",
    host: "",
    port: 443,
    path: "/ws",
    uuid: "",
    password: "",
    fingerprint: "chrome",
    insecure: false,
    alpn: [],
    preferredIpv4: "",
    preferredIpv6: "",
    preferredStack: "auto",
    enabled: true,
  };
}

export function CFRelayModals({
  activeModal,
  cfRelays,
  editingNodeId,
  initialImportTab,
  defaultOptimizeSourceUrl,
  onClose,
  onOpenModal,
  onSaveNode,
  onImportNodes,
  onSnapshotUpdated,
  onToast,
}: CFRelayModalsProps) {
  const isCFModal =
    activeModal === "cf-relay-edit" ||
    activeModal === "cf-relay-optimize" ||
    activeModal === "cf-relay-export";

  // Edit / Import modal state
  const [editTab, setEditTab] = useState<"manual" | "import">("manual");
  const [draft, setDraft] = useState<CFRelayNode>(createEmptyDraft);
  const [portText, setPortText] = useState("443");
  const [alpnText, setAlpnText] = useState("");
  const [showSecret, setShowSecret] = useState(false);
  const [showAdvanced, setShowAdvanced] = useState(false);
  const [importRaw, setImportRaw] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [presets, setPresets] = useState<CFOptimizePreset[]>([]);

  // Optimize modal state
  const [optNodeId, setOptNodeId] = useState("");
  const [optStack, setOptStack] = useState<CFPreferredStack>("auto");
  const [optSourceMode, setOptSourceMode] =
    useState<CFOptimizeSourceMode>("official");
  const [optSourceUrl, setOptSourceUrl] = useState("");
  const [optCustomText, setOptCustomText] = useState("");
  const [optRunning, setOptRunning] = useState(false);
  const [optResult, setOptResult] = useState<CFOptimizeResponse | null>(null);
  const [optError, setOptError] = useState<string | null>(null);
  const [optApplying, setOptApplying] = useState(false);

  // Export modal state
  const [expScope, setExpScope] = useState<"single" | "all">("single");
  const [expFormat, setExpFormat] = useState<CFExportFormat>("clash");
  const [expVariant, setExpVariant] = useState<CFExportVariant>("active");
  const [expContent, setExpContent] = useState("");
  const [expFilename, setExpFilename] = useState("singtail-cf-clash.yaml");
  const [expCount, setExpCount] = useState(0);
  const [expLoading, setExpLoading] = useState(false);
  const [expError, setExpError] = useState<string | null>(null);

  const directDomainPresets = useMemo(
    () => presets.filter((p) => p.kind === "domain_direct"),
    [presets],
  );
  const apiPreset = useMemo(
    () => presets.find((p) => p.kind === "api"),
    [presets],
  );

  // Load built-in presets whenever a CF modal opens
  useEffect(() => {
    if (!isCFModal) {
      return;
    }
    let cancelled = false;
    void daemonClient
      .getCFRelayPresets()
      .then((list) => {
        if (!cancelled) {
          setPresets(list);
        }
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [isCFModal]);

  // Initialize Edit / Import modal
  useEffect(() => {
    if (activeModal !== "cf-relay-edit") {
      return;
    }
    setSubmitting(false);
    setShowSecret(false);
    setImportRaw("");
    const existing = editingNodeId
      ? cfRelays.find((n) => n.id === editingNodeId)
      : undefined;
    if (existing) {
      setEditTab("manual");
      setDraft({ ...existing });
      setPortText(String(existing.port || 443));
      setAlpnText((existing.alpn ?? []).join(", "));
      setShowAdvanced(
        Boolean(
          existing.insecure ||
            (existing.host && existing.host !== existing.serverName) ||
            (existing.alpn && existing.alpn.length > 0),
        ),
      );
    } else {
      setEditTab(initialImportTab ? "import" : "manual");
      setDraft(createEmptyDraft());
      setPortText("443");
      setAlpnText("");
      setShowAdvanced(false);
    }
  }, [activeModal, editingNodeId, initialImportTab, cfRelays]);

  // Initialize Optimize modal
  useEffect(() => {
    if (activeModal !== "cf-relay-optimize") {
      return;
    }
    setOptRunning(false);
    setOptApplying(false);
    setOptError(null);
    setOptResult(null);
    setOptStack("auto");
    setOptSourceMode("official");
    const targetId = editingNodeId || cfRelays[0]?.id || "";
    setOptNodeId(targetId);
    setOptSourceUrl(
      defaultOptimizeSourceUrl || apiPreset?.value || "https://api.uouin.com/cloudflare.html",
    );
  }, [activeModal, editingNodeId, cfRelays, defaultOptimizeSourceUrl, apiPreset]);

  // Initialize Export modal
  useEffect(() => {
    if (activeModal !== "cf-relay-export") {
      return;
    }
    setExpFormat("clash");
    setExpVariant("active");
    setExpScope(editingNodeId ? "single" : "all");
  }, [activeModal, editingNodeId]);

  // Live preview export content when export options change
  useEffect(() => {
    if (activeModal !== "cf-relay-export") {
      return;
    }
    let cancelled = false;
    setExpLoading(true);
    setExpError(null);
    const nodeId = expScope === "single" && editingNodeId ? editingNodeId : "";
    void daemonClient
      .exportCFRelays({
        ...(nodeId ? { nodeId } : {}),
        format: expFormat,
        variant: expVariant,
      })
      .then((res) => {
        if (cancelled) {
          return;
        }
        setExpContent(res.content);
        setExpFilename(res.filename);
        setExpCount(res.count);
      })
      .catch((err: unknown) => {
        if (cancelled) {
          return;
        }
        setExpContent("");
        setExpError(err instanceof Error ? err.message : "导出失败");
      })
      .finally(() => {
        if (!cancelled) {
          setExpLoading(false);
        }
      });
    return () => {
      cancelled = true;
    };
  }, [activeModal, expScope, expFormat, expVariant, editingNodeId]);

  if (!isCFModal) {
    return null;
  }

  const handleSaveManual = async (e: FormEvent) => {
    e.preventDefault();
    if (submitting) {
      return;
    }
    const parsedPort = Number.parseInt(portText.trim(), 10);
    if (!Number.isFinite(parsedPort) || parsedPort < 1 || parsedPort > 65535) {
      onToast("端口须为 1～65535 之间的整数", true);
      return;
    }
    const cleanALPN = alpnText
      .split(",")
      .map((s) => s.trim())
      .filter(Boolean);

    setSubmitting(true);
    try {
      const ok = await onSaveNode({
        ...draft,
        port: parsedPort,
        alpn: cleanALPN,
      });
      if (ok) {
        onClose();
      }
    } finally {
      setSubmitting(false);
    }
  };

  const handleImportFile = async (e: ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    if (!file) {
      return;
    }
    const text = await file.text();
    setImportRaw(text);
  };

  const handleSubmitImport = async (e: FormEvent) => {
    e.preventDefault();
    if (!importRaw.trim() || submitting) {
      return;
    }
    setSubmitting(true);
    try {
      const ok = await onImportNodes(importRaw);
      if (ok) {
        onClose();
      }
    } finally {
      setSubmitting(false);
    }
  };

  const handleRunOptimize = async () => {
    if (optRunning) {
      return;
    }
    setOptRunning(true);
    setOptError(null);
    try {
      const targetNode = cfRelays.find((n) => n.id === optNodeId);
      const res = await daemonClient.optimizeCFRelays({
        ...(optNodeId ? { nodeId: optNodeId } : {}),
        targetStack: optStack,
        sourceMode: optSourceMode,
        ...(optSourceMode === "online" ? { sourceUrl: optSourceUrl.trim() } : {}),
        ...(optSourceMode === "custom" ? { customCandidates: optCustomText } : {}),
        ...(targetNode
          ? { serverName: targetNode.serverName, port: targetNode.port }
          : {}),
        applyBest: false,
      });
      setOptResult(res);
      if (res.candidates.length === 0) {
        setOptError("本轮未测通可用节点，请尝试更换优选来源或协议栈");
      }
    } catch (err: unknown) {
      setOptError(err instanceof Error ? err.message : "优选测速失败");
    } finally {
      setOptRunning(false);
    }
  };

  const handleApplyCandidate = async (
    bestV4?: CFOptimizeCandidate | null,
    bestV6?: CFOptimizeCandidate | null,
  ) => {
    const targetNode = cfRelays.find((n) => n.id === optNodeId);
    if (!targetNode || optApplying) {
      return;
    }
    setOptApplying(true);
    try {
      const primary =
        targetNode.preferredStack === "ipv6" ? (bestV6 ?? bestV4) : (bestV4 ?? bestV6);
      const updatedNode: CFRelayNode = {
        ...targetNode,
        ...(bestV4 ? { preferredIpv4: bestV4.address } : {}),
        ...(bestV6 ? { preferredIpv6: bestV6.address } : {}),
        ...(primary?.latencyMs ? { latencyMs: primary.latencyMs } : {}),
        ...(primary?.speedMbps ? { speedMbps: primary.speedMbps } : {}),
        ...(primary?.colo ? { colo: primary.colo } : {}),
      };
      const snap = await daemonClient.upsertCFRelay(updatedNode);
      onSnapshotUpdated(snap);
      onToast(
        bestV4 && bestV6
          ? `已应用双栈最优 IP（${bestV4.address} / ${bestV6.address}）`
          : `已应用优选 IP：${(bestV4 ?? bestV6)?.address ?? ""}`,
      );
      if (bestV4 && bestV6) {
        onClose();
      }
    } catch (err: unknown) {
      onToast(err instanceof Error ? err.message : "应用优选 IP 失败", true);
    } finally {
      setOptApplying(false);
    }
  };

  const handleCopyText = async (text: string, label = "已复制") => {
    if (!text) {
      return;
    }
    try {
      await navigator.clipboard?.writeText(text);
      onToast(label);
    } catch {
      onToast("复制失败", true);
    }
  };

  const handleDownloadExport = () => {
    if (!expContent) {
      return;
    }
    const blob = new Blob([expContent], { type: "text/plain;charset=utf-8" });
    const blobUrl = URL.createObjectURL(blob);
    const a = document.createElement("a");
    a.href = blobUrl;
    a.download = expFilename || "singtail-cf-export.txt";
    document.body.appendChild(a);
    a.click();
    a.remove();
    URL.revokeObjectURL(blobUrl);
    onToast(`已下载 ${a.download}`);
  };

  return (
    <div
      className="modal-backdrop"
      onClick={(e) => {
        if (e.target === e.currentTarget) {
          onClose();
        }
      }}
    >
      {activeModal === "cf-relay-edit" && (
        <div
          className="modal-panel is-wide"
          role="dialog"
          aria-modal="true"
          aria-label={draft.id ? "编辑 CF 中转节点" : "添加 CF 中转节点"}
        >
          <div className="modal-head">
            <span>{draft.id ? "编辑 CF 中转节点" : "添加 CF 中转节点"}</span>
            <div style={{ display: "flex", alignItems: "center", gap: 6 }}>
              {draft.id && (
                <>
                  <button
                    type="button"
                    className="btn-hairline btn-sm"
                    onClick={() =>
                      onOpenModal("cf-relay-optimize", { nodeId: draft.id })
                    }
                  >
                    优选 IP
                  </button>
                  <button
                    type="button"
                    className="btn-hairline btn-sm"
                    onClick={() =>
                      onOpenModal("cf-relay-export", { nodeId: draft.id })
                    }
                  >
                    导出 Clash / 链接
                  </button>
                </>
              )}
              <button
                type="button"
                className="btn-hairline btn-sm"
                onClick={onClose}
              >
                ESC
              </button>
            </div>
          </div>

          {!draft.id && (
            <div
              style={{
                padding: "10px 16px 0",
                borderBottom: "1px solid var(--border-hairline)",
                background: "var(--bg-surface)",
              }}
            >
              <div
                className="seg-tabs"
                role="tablist"
                aria-label="添加方式"
                style={{ marginBottom: 10 }}
              >
                <button
                  type="button"
                  role="tab"
                  aria-selected={editTab === "manual"}
                  className={`seg-tab ${editTab === "manual" ? "is-active" : ""}`}
                  data-testid="tab-cf-manual"
                  onClick={() => setEditTab("manual")}
                >
                  手动配置
                </button>
                <button
                  type="button"
                  role="tab"
                  aria-selected={editTab === "import"}
                  className={`seg-tab ${editTab === "import" ? "is-active" : ""}`}
                  data-testid="tab-cf-import"
                  onClick={() => setEditTab("import")}
                >
                  从 Clash / 链接导入
                </button>
              </div>
            </div>
          )}

          {editTab === "import" && !draft.id ? (
            <form className="modal-body" onSubmit={handleSubmitImport}>
              <div
                style={{
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "space-between",
                  gap: 8,
                }}
              >
                <span className="form-label">
                  兼容 Clash Verge YAML / vless:// / trojan:// / sing-box JSON
                </span>
                <label className="btn-hairline btn-sm" style={{ cursor: "pointer" }}>
                  选择文件
                  <input
                    type="file"
                    accept=".yaml,.yml,.txt,.json,.conf"
                    hidden
                    onChange={(e) => void handleImportFile(e)}
                  />
                </label>
              </div>
              <textarea
                rows={9}
                className="textarea-sharp"
                data-testid="textarea-cf-import"
                placeholder={IMPORT_PLACEHOLDER}
                value={importRaw}
                onChange={(e) => setImportRaw(e.target.value)}
              />
              <div className="modal-foot" style={{ margin: "4px -16px -16px" }}>
                <button type="button" className="btn-hairline" onClick={onClose}>
                  取消
                </button>
                <button
                  type="submit"
                  className="btn-lime"
                  disabled={submitting || !importRaw.trim()}
                  data-testid="btn-submit-cf-import"
                >
                  {submitting ? "解析中…" : "解析并导入"}
                </button>
              </div>
            </form>
          ) : (
            <form className="modal-body" onSubmit={handleSaveManual}>
              <div className="cf-form-grid">
                <div className="form-field">
                  <label className="form-label" htmlFor="cf-name-inp">
                    节点名称
                  </label>
                  <input
                    id="cf-name-inp"
                    type="text"
                    required
                    className="input-sharp"
                    placeholder="东京 CF 中转"
                    data-testid="input-cf-name"
                    value={draft.name}
                    onChange={(e) =>
                      setDraft((prev) => ({ ...prev, name: e.target.value }))
                    }
                  />
                </div>
                <div className="form-field">
                  <label className="form-label" htmlFor="cf-proto-sel">
                    代理协议
                  </label>
                  <select
                    id="cf-proto-sel"
                    className="select-sharp font-mono-ui"
                    data-testid="select-cf-protocol"
                    value={draft.protocol}
                    onChange={(e) =>
                      setDraft((prev) => ({
                        ...prev,
                        protocol: e.target.value as CFProtocol,
                      }))
                    }
                  >
                    <option value="vless">VLESS</option>
                    <option value="trojan">Trojan</option>
                  </select>
                </div>

                <div className="form-field">
                  <label className="form-label" htmlFor="cf-transport-sel">
                    传输方式
                  </label>
                  <select
                    id="cf-transport-sel"
                    className="select-sharp font-mono-ui"
                    data-testid="select-cf-transport"
                    value={draft.transport}
                    onChange={(e) =>
                      setDraft((prev) => ({
                        ...prev,
                        transport: e.target.value as CFTransport,
                      }))
                    }
                  >
                    <option value="ws">WebSocket (ws · 全平台通用)</option>
                    <option value="httpupgrade">
                      HTTPUpgrade (自动映射 Mihomo)
                    </option>
                  </select>
                </div>

                <div className="form-field">
                  <label className="form-label" htmlFor="cf-port-inp">
                    HTTPS 端口
                  </label>
                  <div style={{ display: "flex", gap: 6 }}>
                    <input
                      id="cf-port-inp"
                      type="text"
                      inputMode="numeric"
                      className="input-sharp font-mono-ui"
                      style={{ width: 84 }}
                      value={portText}
                      onChange={(e) => setPortText(e.target.value)}
                    />
                    <div className="seg-tabs">
                      {CF_TLS_PORTS.map((p) => (
                        <button
                          key={p}
                          type="button"
                          className={`seg-tab font-mono-ui ${portText === String(p) ? "is-active" : ""}`}
                          onClick={() => setPortText(String(p))}
                        >
                          {p}
                        </button>
                      ))}
                    </div>
                  </div>
                </div>

                <div className="form-field">
                  <label className="form-label" htmlFor="cf-sni-inp">
                    域名 / SNI（套 CF 小黄云的域名）
                  </label>
                  <input
                    id="cf-sni-inp"
                    type="text"
                    required
                    className="input-sharp font-mono-ui"
                    placeholder="jp.example.com"
                    data-testid="input-cf-sni"
                    value={draft.serverName}
                    onChange={(e) =>
                      setDraft((prev) => ({
                        ...prev,
                        serverName: e.target.value,
                      }))
                    }
                  />
                </div>

                <div className="form-field">
                  <label className="form-label" htmlFor="cf-path-inp">
                    路径（支持 ?ed=2560）
                  </label>
                  <input
                    id="cf-path-inp"
                    type="text"
                    className="input-sharp font-mono-ui"
                    placeholder="/ws-tunnel?ed=2560"
                    data-testid="input-cf-path"
                    value={draft.path}
                    onChange={(e) =>
                      setDraft((prev) => ({ ...prev, path: e.target.value }))
                    }
                  />
                </div>

                <div className="form-field">
                  <label className="form-label" htmlFor="cf-secret-inp">
                    {draft.protocol === "vless" ? "UUID" : "密码"}
                  </label>
                  <div style={{ display: "flex", gap: 6 }}>
                    <input
                      id="cf-secret-inp"
                      type={showSecret ? "text" : "password"}
                      required
                      className="input-sharp font-mono-ui"
                      style={{ flex: 1, minWidth: 0 }}
                      placeholder={
                        draft.protocol === "vless"
                          ? "xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx"
                          : "输入 Trojan 密码"
                      }
                      data-testid="input-cf-secret"
                      value={
                        draft.protocol === "vless"
                          ? (draft.uuid ?? "")
                          : (draft.password ?? "")
                      }
                      onChange={(e) => {
                        const val = e.target.value;
                        setDraft((prev) =>
                          prev.protocol === "vless"
                            ? { ...prev, uuid: val }
                            : { ...prev, password: val },
                        );
                      }}
                    />
                    <button
                      type="button"
                      className="btn-hairline btn-sm"
                      onClick={() => setShowSecret((prev) => !prev)}
                    >
                      {showSecret ? "隐藏" : "显示"}
                    </button>
                  </div>
                </div>

                <div className="form-field">
                  <label className="form-label" htmlFor="cf-fp-sel">
                    TLS 指纹伪装（uTLS）
                  </label>
                  <select
                    id="cf-fp-sel"
                    className="select-sharp font-mono-ui"
                    value={draft.fingerprint || "chrome"}
                    onChange={(e) =>
                      setDraft((prev) => ({
                        ...prev,
                        fingerprint: e.target.value,
                      }))
                    }
                  >
                    {FINGERPRINT_OPTIONS.map((f) => (
                      <option key={f.value} value={f.value}>
                        {f.label}
                      </option>
                    ))}
                  </select>
                </div>
              </div>

              <div className="cf-form-section">
                <div
                  style={{
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    gap: 8,
                    flexWrap: "wrap",
                  }}
                >
                  <span className="eyebrow-mono">双栈优选连接地址（IPv4 / IPv6）</span>
                  {directDomainPresets.length > 0 && (
                    <select
                      className="select-sharp font-mono-ui"
                      style={{ height: 24, fontSize: 11 }}
                      aria-label="快选公共优选域名"
                      value=""
                      onChange={(e) => {
                        const val = e.target.value;
                        if (!val) {
                          return;
                        }
                        setDraft((prev) => ({
                          ...prev,
                          preferredIpv4: val,
                          preferredIpv6: prev.preferredIpv6 || val,
                        }));
                      }}
                    >
                      <option value="">快填公共优选域名…</option>
                      {directDomainPresets.map((p) => (
                        <option key={p.id} value={p.value}>
                          {p.value}
                        </option>
                      ))}
                    </select>
                  )}
                </div>

                <div className="cf-form-grid">
                  <div className="form-field">
                    <label className="form-label" htmlFor="cf-v4-inp">
                      IPv4 优选地址（IPv4 或优选域名，可留空）
                    </label>
                    <input
                      id="cf-v4-inp"
                      type="text"
                      className="input-sharp font-mono-ui"
                      placeholder="104.16.x.x 或 cf.090227.xyz"
                      data-testid="input-cf-ipv4"
                      value={draft.preferredIpv4 ?? ""}
                      onChange={(e) =>
                        setDraft((prev) => ({
                          ...prev,
                          preferredIpv4: e.target.value,
                        }))
                      }
                    />
                  </div>
                  <div className="form-field">
                    <label className="form-label" htmlFor="cf-v6-inp">
                      IPv6 优选地址（IPv6 或优选域名，可留空）
                    </label>
                    <input
                      id="cf-v6-inp"
                      type="text"
                      className="input-sharp font-mono-ui"
                      placeholder="2606:4700::xxxx 或 cf.090227.xyz"
                      data-testid="input-cf-ipv6"
                      value={draft.preferredIpv6 ?? ""}
                      onChange={(e) =>
                        setDraft((prev) => ({
                          ...prev,
                          preferredIpv6: e.target.value,
                        }))
                      }
                    />
                  </div>
                </div>

                <div
                  style={{
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    gap: 8,
                    flexWrap: "wrap",
                  }}
                >
                  <span className="form-label">双栈模式下默认偏好</span>
                  <div className="seg-tabs" role="group" aria-label="双栈偏好">
                    {(
                      [
                        { value: "auto", label: "跟随全局" },
                        { value: "ipv4", label: "优先 IPv4" },
                        { value: "ipv6", label: "优先 IPv6" },
                      ] as const
                    ).map((opt) => (
                      <button
                        key={opt.value}
                        type="button"
                        className={`seg-tab ${(draft.preferredStack || "auto") === opt.value ? "is-active" : ""}`}
                        onClick={() =>
                          setDraft((prev) => ({
                            ...prev,
                            preferredStack: opt.value,
                          }))
                        }
                      >
                        {opt.label}
                      </button>
                    ))}
                  </div>
                </div>
              </div>

              {showAdvanced && (
                <div className="cf-form-section">
                  <div className="cf-form-grid">
                    <div className="form-field">
                      <label className="form-label" htmlFor="cf-host-inp">
                        自定义 Host 请求头（留空同 SNI）
                      </label>
                      <input
                        id="cf-host-inp"
                        type="text"
                        className="input-sharp font-mono-ui"
                        placeholder={draft.serverName || "jp.example.com"}
                        value={draft.host ?? ""}
                        onChange={(e) =>
                          setDraft((prev) => ({ ...prev, host: e.target.value }))
                        }
                      />
                    </div>
                    <div className="form-field">
                      <label className="form-label" htmlFor="cf-alpn-inp">
                        ALPN（逗号分隔，留空默认）
                      </label>
                      <input
                        id="cf-alpn-inp"
                        type="text"
                        className="input-sharp font-mono-ui"
                        placeholder="http/1.1"
                        value={alpnText}
                        onChange={(e) => setAlpnText(e.target.value)}
                      />
                    </div>
                  </div>
                  <div
                    style={{
                      display: "flex",
                      alignItems: "center",
                      justifyContent: "space-between",
                      gap: 12,
                    }}
                  >
                    <span className="form-label">跳过 TLS 证书校验（allowInsecure）</span>
                    <SharpSwitch
                      checked={Boolean(draft.insecure)}
                      ariaLabel="跳过 TLS 证书校验"
                      onToggle={() =>
                        setDraft((prev) => ({ ...prev, insecure: !prev.insecure }))
                      }
                    />
                  </div>
                  <div
                    style={{
                      display: "flex",
                      alignItems: "center",
                      justifyContent: "space-between",
                      gap: 12,
                    }}
                  >
                    <span className="form-label">启用此节点</span>
                    <SharpSwitch
                      checked={draft.enabled}
                      ariaLabel="启用此节点"
                      onToggle={() =>
                        setDraft((prev) => ({ ...prev, enabled: !prev.enabled }))
                      }
                    />
                  </div>
                </div>
              )}

              <div
                className="modal-foot"
                style={{
                  margin: "4px -16px -16px",
                  justifyContent: "space-between",
                }}
              >
                <button
                  type="button"
                  className="btn-hairline btn-sm"
                  onClick={() => setShowAdvanced((prev) => !prev)}
                >
                  {showAdvanced ? "收起高级项" : "高级选项"}
                </button>
                <div style={{ display: "flex", gap: 8 }}>
                  <button type="button" className="btn-hairline" onClick={onClose}>
                    取消
                  </button>
                  <button
                    type="submit"
                    className="btn-lime"
                    disabled={submitting}
                    data-testid="btn-submit-cf-node"
                  >
                    {submitting ? "保存中…" : "保存节点"}
                  </button>
                </div>
              </div>
            </form>
          )}
        </div>
      )}

      {activeModal === "cf-relay-optimize" && (
        <div
          className="modal-panel is-wide"
          role="dialog"
          aria-modal="true"
          aria-label="CF 双栈智能优选"
        >
          <div className="modal-head">
            <span>CF 双栈智能优选（IPv4 / IPv6）</span>
            <button
              type="button"
              className="btn-hairline btn-sm"
              onClick={onClose}
            >
              ESC
            </button>
          </div>

          <div className="modal-body">
            <div className="cf-form-section">
              <div
                style={{
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "space-between",
                  gap: 10,
                  flexWrap: "wrap",
                }}
              >
                <div style={{ display: "flex", alignItems: "center", gap: 8 }}>
                  <span className="form-label">目标节点</span>
                  <select
                    className="select-sharp"
                    style={{ minWidth: 180 }}
                    data-testid="select-opt-node"
                    value={optNodeId}
                    onChange={(e) => setOptNodeId(e.target.value)}
                  >
                    {cfRelays.length === 0 ? (
                      <option value="">仅测速（尚未添加节点）</option>
                    ) : (
                      <>
                        {cfRelays.map((n) => (
                          <option key={n.id} value={n.id}>
                            {n.name} ({n.serverName})
                          </option>
                        ))}
                        <option value="">仅测速不写回</option>
                      </>
                    )}
                  </select>
                </div>

                <div className="seg-tabs" role="group" aria-label="优选协议栈">
                  {(
                    [
                      { value: "auto", label: "双栈优选" },
                      { value: "ipv4", label: "仅 IPv4" },
                      { value: "ipv6", label: "仅 IPv6" },
                    ] as const
                  ).map((opt) => (
                    <button
                      key={opt.value}
                      type="button"
                      className={`seg-tab ${optStack === opt.value ? "is-active" : ""}`}
                      data-testid={`opt-stack-${opt.value}`}
                      onClick={() => setOptStack(opt.value)}
                    >
                      {opt.label}
                    </button>
                  ))}
                </div>
              </div>

              <div
                style={{
                  display: "flex",
                  alignItems: "center",
                  justifyContent: "space-between",
                  gap: 10,
                  flexWrap: "wrap",
                }}
              >
                <div className="seg-tabs" role="tablist" aria-label="优选来源">
                  {(
                    [
                      { value: "official", label: "官方 CF 段" },
                      { value: "domains", label: "公共优选域名池" },
                      { value: "online", label: "在线优选服务" },
                      { value: "custom", label: "自定义候选" },
                    ] as const
                  ).map((m) => (
                    <button
                      key={m.value}
                      type="button"
                      className={`seg-tab ${optSourceMode === m.value ? "is-active" : ""}`}
                      data-testid={`opt-source-${m.value}`}
                      onClick={() => setOptSourceMode(m.value)}
                    >
                      {m.label}
                    </button>
                  ))}
                </div>

                <button
                  type="button"
                  className="btn-lime"
                  disabled={optRunning}
                  data-testid="btn-start-cf-optimize"
                  onClick={() => void handleRunOptimize()}
                >
                  {optRunning ? "两阶段优选测速中…" : "开始智能优选"}
                </button>
              </div>

              {optSourceMode === "online" && (
                <div className="form-field">
                  <label className="form-label" htmlFor="opt-url-inp">
                    在线优选服务接口 URL（兼容纯文本 IP 列表 / CSV / 常见 JSON 接口）
                  </label>
                  <input
                    id="opt-url-inp"
                    type="text"
                    className="input-sharp font-mono-ui"
                    placeholder="https://api.uouin.com/cloudflare.html"
                    value={optSourceUrl}
                    onChange={(e) => setOptSourceUrl(e.target.value)}
                  />
                </div>
              )}

              {optSourceMode === "custom" && (
                <div className="form-field">
                  <label className="form-label" htmlFor="opt-custom-area">
                    粘贴候选 IPv4 / IPv6 / 优选域名（每行一条或逗号分隔）
                  </label>
                  <textarea
                    id="opt-custom-area"
                    rows={3}
                    className="textarea-sharp"
                    placeholder={"104.16.12.34\n[2606:4700::6810:1234]:443\ncf.090227.xyz"}
                    value={optCustomText}
                    onChange={(e) => setOptCustomText(e.target.value)}
                  />
                </div>
              )}
            </div>

            {optError && (
              <div
                className="inline-banner is-rollback"
                role="alert"
                style={{ border: "1px solid var(--status-red-border)" }}
              >
                <span>{optError}</span>
              </div>
            )}

            {optResult?.warning && (
              <div
                className="inline-banner is-verifying"
                role="status"
                style={{ border: "1px solid var(--status-amber-border)" }}
              >
                <span>{optResult.warning}</span>
              </div>
            )}

            {optResult && (
              <>
                <div className="cf-winner-grid">
                  <div className="cf-winner-cell">
                    <div className="eyebrow-mono">最优 IPv4</div>
                    {optResult.bestIpv4 ? (
                      <>
                        <div
                          className="font-mono-ui selectable-text truncate"
                          style={{
                            fontSize: 13.5,
                            fontWeight: 700,
                            color: "var(--accent-text)",
                          }}
                        >
                          {optResult.bestIpv4.address}
                        </div>
                        <div
                          className="font-mono-ui"
                          style={{
                            fontSize: 11.5,
                            color: "var(--text-muted)",
                            display: "flex",
                            gap: 8,
                            flexWrap: "wrap",
                          }}
                        >
                          <span>{optResult.bestIpv4.coloName || "CF"}</span>
                          <span>{optResult.bestIpv4.latencyMs} ms</span>
                          <span>{optResult.bestIpv4.speedMbps.toFixed(1)} MB/s</span>
                        </div>
                      </>
                    ) : (
                      <span style={{ fontSize: 12, color: "var(--text-subtle)" }}>
                        暂无可用结果
                      </span>
                    )}
                  </div>

                  <div className="cf-winner-cell">
                    <div className="eyebrow-mono">最优 IPv6</div>
                    {optResult.bestIpv6 ? (
                      <>
                        <div
                          className="font-mono-ui selectable-text truncate"
                          style={{
                            fontSize: 13.5,
                            fontWeight: 700,
                            color: "var(--status-cyan)",
                          }}
                        >
                          {optResult.bestIpv6.address}
                        </div>
                        <div
                          className="font-mono-ui"
                          style={{
                            fontSize: 11.5,
                            color: "var(--text-muted)",
                            display: "flex",
                            gap: 8,
                            flexWrap: "wrap",
                          }}
                        >
                          <span>{optResult.bestIpv6.coloName || "CF"}</span>
                          <span>{optResult.bestIpv6.latencyMs} ms</span>
                          <span>{optResult.bestIpv6.speedMbps.toFixed(1)} MB/s</span>
                        </div>
                      </>
                    ) : (
                      <span style={{ fontSize: 12, color: "var(--text-subtle)" }}>
                        暂无可用结果
                      </span>
                    )}
                  </div>
                </div>

                <div
                  style={{
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    gap: 8,
                    flexWrap: "wrap",
                  }}
                >
                  <span
                    className="font-mono-ui"
                    style={{ fontSize: 11.5, color: "var(--text-muted)" }}
                  >
                    {optResult.sourceSummary} · 探测 {optResult.testedCount} 个 · 耗时{" "}
                    {(optResult.durationMs / 1000).toFixed(1)}s
                  </span>
                  {optNodeId && (optResult.bestIpv4 || optResult.bestIpv6) && (
                    <button
                      type="button"
                      className="btn-lime btn-sm"
                      disabled={optApplying}
                      data-testid="btn-apply-best-cf"
                      onClick={() =>
                        void handleApplyCandidate(
                          optResult.bestIpv4,
                          optResult.bestIpv6,
                        )
                      }
                    >
                      {optApplying ? "应用中…" : "一键应用最优结果"}
                    </button>
                  )}
                </div>

                {optResult.candidates.length > 0 && (
                  <div className="cf-table-scroll">
                    <table className="data-table">
                      <thead>
                        <tr>
                          <th>边缘 IP</th>
                          <th style={{ width: 64 }}>协议</th>
                          <th style={{ width: 96 }}>机房</th>
                          <th style={{ width: 76 }}>延迟</th>
                          <th style={{ width: 92 }}>速率</th>
                          <th style={{ width: 116, textAlign: "right" }}>操作</th>
                        </tr>
                      </thead>
                      <tbody>
                        {optResult.candidates.map((c) => (
                          <tr key={`${c.family}-${c.address}`}>
                            <td
                              className="font-mono-ui selectable-text"
                              title={c.address}
                              style={{ color: "var(--text-primary)" }}
                            >
                              {c.address}
                            </td>
                            <td>
                              <span
                                className={`tag-sharp ${c.family === "ipv6" ? "tag-cyan" : "tag-lime-outline"}`}
                              >
                                {c.family.toUpperCase()}
                              </span>
                            </td>
                            <td className="font-mono-ui">{c.coloName || c.colo || "—"}</td>
                            <td className="font-mono-ui">{c.latencyMs} ms</td>
                            <td className="font-mono-ui">
                              {c.speedMbps > 0 ? `${c.speedMbps.toFixed(1)} MB/s` : "—"}
                            </td>
                            <td style={{ textAlign: "right" }}>
                              {optNodeId ? (
                                <button
                                  type="button"
                                  className="btn-hairline btn-sm"
                                  disabled={optApplying}
                                  onClick={() =>
                                    void handleApplyCandidate(
                                      c.family === "ipv4" ? c : null,
                                      c.family === "ipv6" ? c : null,
                                    )
                                  }
                                >
                                  设为 {c.family === "ipv6" ? "IPv6" : "IPv4"}
                                </button>
                              ) : (
                                <button
                                  type="button"
                                  className="btn-hairline btn-sm"
                                  onClick={() =>
                                    void handleCopyText(c.address, `已复制 ${c.address}`)
                                  }
                                >
                                  复制
                                </button>
                              )}
                            </td>
                          </tr>
                        ))}
                      </tbody>
                    </table>
                  </div>
                )}
              </>
            )}
          </div>
        </div>
      )}

      {activeModal === "cf-relay-export" && (
        <div
          className="modal-panel is-wide"
          role="dialog"
          aria-modal="true"
          aria-label="导出 CF 中转配置"
        >
          <div className="modal-head">
            <span>导出跨平台配置（Clash Verge / 分享链接 / sing-box）</span>
            <button
              type="button"
              className="btn-hairline btn-sm"
              onClick={onClose}
            >
              ESC
            </button>
          </div>

          <div className="modal-body">
            <div
              style={{
                display: "flex",
                alignItems: "center",
                justifyContent: "space-between",
                gap: 8,
                flexWrap: "wrap",
              }}
            >
              <div className="seg-tabs" role="tablist" aria-label="导出格式">
                {(
                  [
                    { value: "clash", label: "Clash Verge (YAML)" },
                    { value: "uri", label: "分享链接 (URI)" },
                    { value: "singbox", label: "sing-box (JSON)" },
                  ] as const
                ).map((fmt) => (
                  <button
                    key={fmt.value}
                    type="button"
                    className={`seg-tab ${expFormat === fmt.value ? "is-active" : ""}`}
                    data-testid={`exp-fmt-${fmt.value}`}
                    onClick={() => setExpFormat(fmt.value)}
                  >
                    {fmt.label}
                  </button>
                ))}
              </div>

              {editingNodeId && cfRelays.length > 1 && (
                <div className="seg-tabs" role="group" aria-label="导出范围">
                  <button
                    type="button"
                    className={`seg-tab ${expScope === "single" ? "is-active" : ""}`}
                    onClick={() => setExpScope("single")}
                  >
                    当前节点
                  </button>
                  <button
                    type="button"
                    className={`seg-tab ${expScope === "all" ? "is-active" : ""}`}
                    onClick={() => setExpScope("all")}
                  >
                    全部 ({cfRelays.length})
                  </button>
                </div>
              )}
            </div>

            <div
              style={{
                display: "flex",
                alignItems: "center",
                justifyContent: "space-between",
                gap: 8,
                flexWrap: "wrap",
              }}
            >
              <span className="form-label">地址版本</span>
              <div className="seg-tabs" role="group" aria-label="导出地址版本">
                {(
                  [
                    { value: "active", label: "当前生效" },
                    { value: "ipv4", label: "IPv4" },
                    { value: "ipv6", label: "IPv6" },
                    { value: "dual", label: "IPv4 + IPv6 双节点" },
                  ] as const
                ).map((v) => (
                  <button
                    key={v.value}
                    type="button"
                    className={`seg-tab ${expVariant === v.value ? "is-active" : ""}`}
                    data-testid={`exp-var-${v.value}`}
                    onClick={() => setExpVariant(v.value)}
                  >
                    {v.label}
                  </button>
                ))}
              </div>
            </div>

            {expError ? (
              <div
                className="inline-banner is-rollback"
                style={{ border: "1px solid var(--status-red-border)" }}
              >
                <span>{expError}</span>
              </div>
            ) : (
              <textarea
                rows={13}
                readOnly
                className="textarea-sharp selectable-text"
                data-testid="textarea-cf-export"
                value={expLoading ? "正在生成配置…" : expContent}
              />
            )}

            <div
              className="modal-foot"
              style={{
                margin: "4px -16px -16px",
                justifyContent: "space-between",
              }}
            >
              <span
                className="font-mono-ui"
                style={{ fontSize: 11.5, color: "var(--text-muted)" }}
              >
                共 {expCount} 条节点 · {expFilename}
              </span>
              <div style={{ display: "flex", gap: 8 }}>
                <button
                  type="button"
                  className="btn-hairline"
                  disabled={expLoading || !expContent}
                  onClick={handleDownloadExport}
                >
                  下载文件
                </button>
                <button
                  type="button"
                  className="btn-lime"
                  disabled={expLoading || !expContent}
                  data-testid="btn-copy-cf-export"
                  onClick={() =>
                    void handleCopyText(expContent, "已复制跨平台节点配置")
                  }
                >
                  一键复制
                </button>
              </div>
            </div>
          </div>
        </div>
      )}
    </div>
  );
}
