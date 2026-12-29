import { useCallback, useEffect, useRef, useState } from "react";
import { BrandMark } from "./components/BrandMark";
import { CFRelayModals } from "./components/CFRelayModals";
import { CmdkPalette } from "./components/CmdkPalette";
import { Modals } from "./components/Modals";
import { SharpSwitch } from "./components/SharpSwitch";
import { ConnectionsView } from "./features/ConnectionsView";
import { OverviewView } from "./features/OverviewView";
import { ProvidersView } from "./features/ProvidersView";
import { RulesView } from "./features/RulesView";
import { SettingsView } from "./features/SettingsView";
import {
  type AddProviderPayload,
  type AddRulePayload,
  type ImportOrgStateDirPayload,
  type StartOrgLoginPayload,
  daemonClient,
} from "./services/daemonClient";
import {
  getActiveExit,
  getTunStatusDisplay,
  type ModalKind,
  type TunPendingAction,
  type ViewId,
} from "./state/selectors";
import { SIDEBAR_PROXY_MODE_OPTIONS } from "./state/networkSettings";
import type {
  CFRelayNode,
  DashboardSnapshot,
  ExitTransportMode,
  OrgLoginSession,
  ProxyMode,
  RoutingMode,
  RuleAction,
  SanitizedExport,
  SystemSettings,
  TrafficPeriodKey,
} from "./types/contract";

interface WailsRuntime {
  WindowMinimise?: () => void;
  WindowToggleMaximise?: () => void;
  WindowHide?: () => void;
  Hide?: () => void;
  BrowserOpenURL?: (url: string) => void;
}

interface ToastState {
  id: number;
  message: string;
  isError: boolean;
}

const MODES: ReadonlyArray<{ id: RoutingMode; label: string }> = [
  { id: "rule", label: "规则" },
  { id: "global", label: "全局" },
  { id: "direct", label: "直连" },
];

function getInitialTheme(): "dark" | "light" {
  try {
    const saved = localStorage.getItem("singtail-theme");
    if (saved === "light" || saved === "dark") {
      return saved;
    }
  } catch {
    // Ignore storage access errors
  }
  return document.documentElement.getAttribute("data-theme") === "light"
    ? "light"
    : "dark";
}

function getWailsRuntime(): WailsRuntime | undefined {
  return (window as unknown as { runtime?: WailsRuntime }).runtime;
}

export function App() {
  const [theme, setTheme] = useState<"dark" | "light">(getInitialTheme);
  const [snapshot, setSnapshot] = useState<DashboardSnapshot | null>(null);
  const [loadError, setLoadError] = useState<string | null>(null);
  const [activeView, setActiveView] = useState<ViewId>("overview");
  const [trafficPeriod, setTrafficPeriod] = useState<TrafficPeriodKey>("live");
  const [cmdkOpen, setCmdkOpen] = useState(false);
  const [activeModal, setActiveModal] = useState<ModalKind>(null);
  const [cfModalNodeId, setCfModalNodeId] = useState<string | null>(null);
  const [cfModalImportTab, setCfModalImportTab] = useState(false);
  const [connPaused, setConnPaused] = useState(false);
  const [pinging, setPinging] = useState(false);
  const [refreshingProviders, setRefreshingProviders] = useState(false);
  const [savingSettings, setSavingSettings] = useState(false);
  const [tunActionPending, setTunActionPending] = useState<TunPendingAction>(null);
  const [toast, setToast] = useState<ToastState | null>(null);

  const toastTimerRef = useRef<number | undefined>(undefined);
  const pollInFlightRef = useRef(false);
  const periodRef = useRef<TrafficPeriodKey>(trafficPeriod);
  const connPausedRef = useRef(connPaused);
  const tunPendingRef = useRef<TunPendingAction>(tunActionPending);
  const versionRef = useRef(0);

  periodRef.current = trafficPeriod;
  connPausedRef.current = connPaused;
  tunPendingRef.current = tunActionPending;

  useEffect(() => {
    document.documentElement.setAttribute("data-theme", theme);
    try {
      localStorage.setItem("singtail-theme", theme);
    } catch {
      // Ignore storage access errors
    }
  }, [theme]);

  const showToast = useCallback((message: string, isError = false) => {
    window.clearTimeout(toastTimerRef.current);
    setToast({ id: Date.now(), message, isError });
    toastTimerRef.current = window.setTimeout(
      () => {
        setToast(null);
      },
      isError ? 5000 : 2800,
    );
  }, []);

  useEffect(() => {
    return () => {
      window.clearTimeout(toastTimerRef.current);
    };
  }, []);

  const mergeSnapshot = useCallback(
    (incoming: DashboardSnapshot, preservePeriodTraffic = false) => {
      setSnapshot((prev) => {
        const nextTraffic =
          preservePeriodTraffic &&
          prev &&
          incoming.traffic.period !== periodRef.current
            ? prev.traffic
            : incoming.traffic;
        const nextConnections =
          connPausedRef.current && prev ? prev.connections : incoming.connections;
        const nextBannerNotice =
          tunPendingRef.current !== null && !incoming.bannerNotice && prev?.bannerNotice
            ? prev.bannerNotice
            : incoming.bannerNotice;
        return {
          ...incoming,
          bannerNotice: nextBannerNotice,
          traffic: nextTraffic,
          connections: nextConnections,
        };
      });
    },
    [],
  );

  const loadSnapshot = useCallback(
    async (period: TrafficPeriodKey) => {
      const reqVersion = ++versionRef.current;
      try {
        const data = await daemonClient.getSnapshot(period);
        if (versionRef.current !== reqVersion || periodRef.current !== period) {
          return;
        }
        setLoadError(null);
        mergeSnapshot(data, false);
      } catch (err: unknown) {
        const msg = err instanceof Error ? err.message : "无法连接守护服务";
        setLoadError(msg);
      }
    },
    [mergeSnapshot],
  );

  useEffect(() => {
    void loadSnapshot("live");
  }, [loadSnapshot]);

  // Live 1s polling in overview/live view or active connections view
  useEffect(() => {
    const shouldPoll =
      activeView === "overview" || (activeView === "connections" && !connPaused);
    if (!shouldPoll) {
      return;
    }

    const pollMs =
      trafficPeriod === "live" || activeView === "connections" ? 1000 : 2000;

    const timer = window.setInterval(() => {
      if (pollInFlightRef.current) {
        return;
      }
      const reqPeriod = periodRef.current;
      const reqVersion = versionRef.current;
      pollInFlightRef.current = true;

      void daemonClient
        .getSnapshot(reqPeriod)
        .then((data) => {
          if (versionRef.current !== reqVersion || periodRef.current !== reqPeriod) {
            return;
          }
          setLoadError(null);
          mergeSnapshot(data, false);
        })
        .catch(() => {
          // Keep current snapshot on transient poll errors
        })
        .finally(() => {
          pollInFlightRef.current = false;
        });
    }, pollMs);

    return () => {
      window.clearInterval(timer);
    };
  }, [trafficPeriod, activeView, connPaused, mergeSnapshot]);

  // Global keyboard shortcuts (Ctrl+K, Esc)
  useEffect(() => {
    const handleKeyDown = (e: KeyboardEvent) => {
      if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === "k") {
        e.preventDefault();
        setCmdkOpen((prev) => !prev);
      } else if (e.key === "Escape") {
        setCmdkOpen(false);
        setActiveModal(null);
      }
    };
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, []);

  const runMutation = useCallback(
    async (
      action: () => Promise<DashboardSnapshot>,
      toastText?: string,
      nextView?: ViewId,
    ): Promise<DashboardSnapshot | null> => {
      const reqVersion = ++versionRef.current;
      try {
        const data = await action();
        mergeSnapshot(data, true);
        const activePeriod = periodRef.current;
        if (data.traffic.period !== activePeriod) {
          void daemonClient
            .getSnapshot(activePeriod)
            .then((refreshed) => {
              if (
                versionRef.current !== reqVersion ||
                periodRef.current !== activePeriod
              ) {
                return;
              }
              mergeSnapshot(refreshed, false);
            })
            .catch(() => {});
        }
        if (nextView) {
          setActiveView(nextView);
        }
        if (toastText) {
          showToast(toastText);
        }
        return data;
      } catch (err: unknown) {
        const msg = err instanceof Error ? err.message : "操作失败";
        showToast(msg, true);
        return null;
      }
    },
    [mergeSnapshot, showToast],
  );

  const openModal = useCallback(
    (
      modal: Exclude<ModalKind, null>,
      opts?: { nodeId?: string | null; importTab?: boolean },
    ) => {
      setCfModalNodeId(opts?.nodeId ?? null);
      setCfModalImportTab(Boolean(opts?.importTab));
      setActiveModal(modal);
    },
    [],
  );

  const handleSaveCFRelay = useCallback(
    async (node: CFRelayNode): Promise<boolean> => {
      const data = await runMutation(
        () => daemonClient.upsertCFRelay(node),
        node.id ? "CF 中转节点已更新" : "已添加 CF 中转节点",
      );
      return data !== null;
    },
    [runMutation],
  );

  const handleDeleteCFRelay = useCallback(
    (id: string) => {
      void runMutation(() => daemonClient.deleteCFRelay(id), "已删除 CF 中转节点");
    },
    [runMutation],
  );

  const handleImportCFRelays = useCallback(
    async (rawText: string): Promise<boolean> => {
      try {
        const res = await daemonClient.importCFRelays(rawText);
        mergeSnapshot(res.snapshot, true);
        showToast(`已导入 ${res.imported} 个 CF 中转节点`);
        return true;
      } catch (err: unknown) {
        showToast(err instanceof Error ? err.message : "导入失败", true);
        return false;
      }
    },
    [mergeSnapshot, showToast],
  );

  const handleChangePeriod = useCallback(
    (period: TrafficPeriodKey) => {
      setTrafficPeriod(period);
      periodRef.current = period;
      void loadSnapshot(period);
    },
    [loadSnapshot],
  );

  const handleToggleTun = useCallback(async () => {
    if (!snapshot || tunPendingRef.current !== null || snapshot.tunPending) {
      return;
    }
    const nextEnabled = !snapshot.tunEnabled;
    const pendingAction: TunPendingAction = nextEnabled ? "enabling" : "disabling";
    const active = getActiveExit(snapshot.exitNodes, snapshot.activeExitId);
    const currentProxyMode: ProxyMode =
      snapshot.settings.proxyMode === "mixed" ? "mixed" : "tun";
    const modeLabel = currentProxyMode === "mixed" ? "混合代理" : "虚拟网卡";
    const needsPrivilege =
      currentProxyMode === "tun" ||
      (snapshot.orgs.length > 0 &&
        Boolean(snapshot.settings.exitTransport) &&
        snapshot.settings.exitTransport !== "auto");

    tunPendingRef.current = pendingAction;
    setTunActionPending(pendingAction);
    if (nextEnabled) {
      setSnapshot((prev) =>
        prev
          ? {
              ...prev,
              tunPending: true,
              bannerNotice: {
                kind: "verifying",
                text:
                  snapshot.routingMode === "direct"
                    ? `正在开启${modeLabel}并启动内核…`
                    : `正在开启${modeLabel}并核验 ${active?.label ?? "当前出口"} 连通性…`,
              },
            }
          : prev,
      );
    }

    try {
      const data =
        nextEnabled && snapshot.privileged === false && needsPrivilege
          ? await runMutation(async () => {
              await daemonClient.elevatePrivilege();
              return daemonClient.setTun(true);
            }, "已授权后台服务并开启 TUN")
          : await runMutation(
              () => daemonClient.setTun(nextEnabled),
              nextEnabled
                ? currentProxyMode === "mixed"
                  ? "混合代理已开启"
                  : "TUN 已开启"
                : currentProxyMode === "mixed"
                  ? "混合代理已关闭"
                  : "TUN 已关闭",
            );
      if (!data) {
        tunPendingRef.current = null;
        setTunActionPending(null);
        await loadSnapshot(periodRef.current);
      }
    } finally {
      tunPendingRef.current = null;
      setTunActionPending(null);
    }
  }, [snapshot, runMutation, loadSnapshot]);

  const handleElevatePrivilege = useCallback(() => {
    void runMutation(
      () => daemonClient.elevatePrivilege(),
      "后台服务已就绪",
    );
  }, [runMutation]);

  const handleSetMode = useCallback(
    (mode: RoutingMode) => {
      void runMutation(() => daemonClient.setMode(mode));
    },
    [runMutation],
  );

  const handleSwitchExit = useCallback(
    async (exitId: string) => {
      if (!snapshot) {
        return;
      }
      if (snapshot.verifyingExitId || exitId === snapshot.activeExitId) {
        return;
      }
      const target = snapshot.exitNodes.find((n) => n.id === exitId);
      if (!target) {
        return;
      }

      setSnapshot((prev) =>
        prev
          ? {
              ...prev,
              verifyingExitId: target.id,
              bannerNotice: {
                kind: "verifying",
                text: `正在切换至 ${target.label} 并核验出口 IP…`,
              },
            }
          : prev,
      );

      const data = await runMutation(() => daemonClient.switchExit(exitId));
      if (!data) {
        setSnapshot((prev) =>
          prev
            ? {
                ...prev,
                verifyingExitId: undefined,
                bannerNotice: null,
              }
            : prev,
        );
        return;
      }

      if (data.bannerNotice?.kind === "rollback") {
        showToast(data.bannerNotice.text, true);
      } else {
        const current = getActiveExit(data.exitNodes, data.activeExitId);
        if (current) {
          const displayIp =
            current.publicIp && current.publicIp !== "-"
              ? current.publicIp
              : current.endpoint || current.tailscaleIp;
          showToast(
            displayIp
              ? `已切换至 ${current.label} (${displayIp})`
              : `已切换至 ${current.label}`,
          );
        }
      }
    },
    [snapshot, runMutation, showToast],
  );

  const handlePingNodes = useCallback(() => {
    if (pinging) {
      return;
    }
    setPinging(true);
    void runMutation(() => daemonClient.pingExits(), "延迟已刷新").finally(() => {
      setPinging(false);
    });
  }, [pinging, runMutation]);

  const handleDismissBanner = useCallback(() => {
    setSnapshot((prev) => (prev ? { ...prev, bannerNotice: null } : prev));
    void runMutation(() => daemonClient.dismissBanner());
  }, [runMutation]);

  const handleAddRule = useCallback(
    async (payload: AddRulePayload): Promise<boolean> => {
      const data = await runMutation(
        () => daemonClient.addRule(payload),
        `已添加规则：${payload.payload}`,
        "rules",
      );
      return data !== null;
    },
    [runMutation],
  );

  const handleImportRules = useCallback(
    async (rawText: string): Promise<boolean> => {
      const data = await runMutation(
        () => daemonClient.importRules(rawText),
        "规则导入完成",
        "rules",
      );
      return data !== null;
    },
    [runMutation],
  );

  const handleToggleRule = useCallback(
    (ruleId: string) => {
      void runMutation(() => daemonClient.toggleRule(ruleId));
    },
    [runMutation],
  );

  const handleMoveRule = useCallback(
    (ruleId: string, direction: -1 | 1) => {
      void runMutation(() => daemonClient.moveRule(ruleId, direction));
    },
    [runMutation],
  );

  const handleDeleteRule = useCallback(
    (ruleId: string) => {
      void runMutation(() => daemonClient.deleteRule(ruleId));
    },
    [runMutation],
  );

  const handleQuickRule = useCallback(
    (connId: string, matchKind: "domain" | "process", action: RuleAction) => {
      void runMutation(
        () => daemonClient.quickRule({ connId, matchKind, action }),
        "已写入分流规则",
      );
    },
    [runMutation],
  );

  const handleRefreshProviders = useCallback(() => {
    if (refreshingProviders) {
      return;
    }
    setRefreshingProviders(true);
    void runMutation(
      () => daemonClient.refreshProviders(),
      "规则集已全部更新",
    ).finally(() => {
      setRefreshingProviders(false);
    });
  }, [refreshingProviders, runMutation]);

  const handleAddProvider = useCallback(
    async (payload: AddProviderPayload): Promise<boolean> => {
      const data = await runMutation(
        () => daemonClient.addProvider(payload),
        `已添加订阅：${payload.tag}`,
        "providers",
      );
      return data !== null;
    },
    [runMutation],
  );

  const handleStartOrgLogin = useCallback(
    (payload: StartOrgLoginPayload): Promise<OrgLoginSession> => {
      return daemonClient.startOrgLogin(payload);
    },
    [],
  );

  const handlePollOrgLogin = useCallback(
    (sessionId: string): Promise<OrgLoginSession> => {
      return daemonClient.pollOrgLogin(sessionId);
    },
    [],
  );

  const handleOrgAuthenticated = useCallback(async () => {
    await loadSnapshot(periodRef.current);
  }, [loadSnapshot]);

  const handleImportOrgDir = useCallback(
    async (payload: ImportOrgStateDirPayload): Promise<boolean> => {
      const data = await daemonClient.importOrgStateDir(payload);
      mergeSnapshot(data, true);
      const activePeriod = periodRef.current;
      if (data.traffic.period !== activePeriod) {
        void loadSnapshot(activePeriod);
      }
      showToast("已导入组织并同步节点");
      return true;
    },
    [mergeSnapshot, loadSnapshot, showToast],
  );

  const handleSyncOrg = useCallback(
    (orgId: string) => {
      void runMutation(() => daemonClient.syncOrg(orgId), "已同步");
    },
    [runMutation],
  );

  const handleRemoveOrg = useCallback(
    (orgId: string) => {
      void runMutation(() => daemonClient.removeOrg(orgId), "已移除组织");
    },
    [runMutation],
  );

  const handleUpdateSettings = useCallback(
    async (next: SystemSettings): Promise<boolean> => {
      if (savingSettings) {
        return false;
      }
      setSavingSettings(true);
      try {
        const toastMsg = snapshot?.tunEnabled ? "设置已保存并生效" : "设置已保存";
        const data = await runMutation(
          () => daemonClient.updateSettings(next),
          toastMsg,
        );
        return data !== null;
      } finally {
        setSavingSettings(false);
      }
    },
    [savingSettings, snapshot?.tunEnabled, runMutation],
  );

  const handleChangeExitTransport = useCallback(
    (mode: ExitTransportMode) => {
      if (!snapshot || savingSettings) {
        return;
      }
      const current = snapshot.settings.exitTransport || "auto";
      if (current === mode) {
        return;
      }
      void handleUpdateSettings({
        ...snapshot.settings,
        exitTransport: mode,
      });
    },
    [snapshot, savingSettings, handleUpdateSettings],
  );

  const handleChangeProxyMode = useCallback(
    (mode: ProxyMode) => {
      if (!snapshot || savingSettings || tunPendingRef.current !== null || snapshot.tunPending) {
        return;
      }
      const current: ProxyMode =
        snapshot.settings.proxyMode === "mixed" ? "mixed" : "tun";
      if (current === mode) {
        return;
      }
      void handleUpdateSettings({
        ...snapshot.settings,
        proxyMode: mode,
      });
    },
    [snapshot, savingSettings, handleUpdateSettings],
  );

  const handleFetchExport = useCallback((): Promise<SanitizedExport> => {
    return daemonClient.exportConfig();
  }, []);

  const handleOpenExternalUrl = useCallback((url: string) => {
    const trimmed = url.trim();
    if (!trimmed) {
      return;
    }
    const rt = getWailsRuntime();
    if (rt?.BrowserOpenURL) {
      rt.BrowserOpenURL(trimmed);
      return;
    }
    void daemonClient.openExternalUrl(trimmed).catch(() => {
      window.open(trimmed, "_blank", "noopener,noreferrer");
    });
  }, []);

  const handleWindowMinimize = () => {
    getWailsRuntime()?.WindowMinimise?.();
  };

  const handleWindowMaximize = () => {
    getWailsRuntime()?.WindowToggleMaximise?.();
  };

  const handleWindowClose = () => {
    const rt = getWailsRuntime();
    if (rt?.WindowHide) {
      rt.WindowHide();
    } else {
      rt?.Hide?.();
    }
  };

  const activeExit = snapshot
    ? getActiveExit(snapshot.exitNodes, snapshot.activeExitId)
    : undefined;
  const activeProxyMode: ProxyMode =
    snapshot?.settings.proxyMode === "mixed" ? "mixed" : "tun";
  const tunStatus = getTunStatusDisplay(
    Boolean(snapshot?.tunEnabled),
    snapshot?.tunPending,
    tunActionPending,
    activeProxyMode,
  );

  const navItems: ReadonlyArray<{
    id: ViewId;
    label: string;
    count: number;
  }> = [
    {
      id: "overview",
      label: "总览与出口",
      count: snapshot?.exitNodes.length ?? 0,
    },
    { id: "rules", label: "分流规则", count: snapshot?.rules.length ?? 0 },
    {
      id: "providers",
      label: "规则集",
      count: snapshot?.providers.length ?? 0,
    },
    {
      id: "connections",
      label: "实时连接",
      count: snapshot?.connections.length ?? 0,
    },
    {
      id: "settings",
      label: "设置",
      count: (snapshot?.orgs.length ?? 0) + (snapshot?.cfRelays?.length ?? 0),
    },
  ];

  const renderNavIcon = (id: ViewId) => {
    switch (id) {
      case "overview":
        return (
          <svg
            className="rail-nav-icon"
            viewBox="0 0 16 16"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.5"
            aria-hidden="true"
          >
            <rect x="2" y="2" width="5" height="5" />
            <rect x="9" y="2" width="5" height="5" />
            <rect x="2" y="9" width="5" height="5" />
            <rect x="9" y="9" width="5" height="5" />
          </svg>
        );
      case "rules":
        return (
          <svg
            className="rail-nav-icon"
            viewBox="0 0 16 16"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.5"
            aria-hidden="true"
          >
            <path d="M2 4h12M2 8h8M2 12h10" />
            <circle cx="13" cy="8" r="1.5" />
          </svg>
        );
      case "providers":
        return (
          <svg
            className="rail-nav-icon"
            viewBox="0 0 16 16"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.5"
            aria-hidden="true"
          >
            <path d="M2.5 3.5h11v9h-11z" />
            <path d="M2.5 6.5h11M6 6.5v6" />
          </svg>
        );
      case "connections":
        return (
          <svg
            className="rail-nav-icon"
            viewBox="0 0 16 16"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.5"
            aria-hidden="true"
          >
            <path d="M2 10l3-4 3 5 3-6 3 5" />
          </svg>
        );
      case "settings":
        return (
          <svg
            className="rail-nav-icon"
            viewBox="0 0 16 16"
            fill="none"
            stroke="currentColor"
            strokeWidth="1.5"
            aria-hidden="true"
          >
            <circle cx="8" cy="8" r="2.5" />
            <path d="M8 1.8v2M8 12.2v2M1.8 8h2M12.2 8h2M3.6 3.6l1.4 1.4M11 11l1.4 1.4M12.4 3.6L11 5M5 11l-1.4 1.4" />
          </svg>
        );
    }
  };

  return (
    <>
      <div className="desktop-window">
        <header
          className="window-titlebar"
          onDoubleClick={(e) => {
            if ((e.target as HTMLElement).closest("button, input, a")) {
              return;
            }
            handleWindowMaximize();
          }}
        >
          <div className="titlebar-brand">
            <BrandMark />
            <span className="brand-wordmark font-pixel-brand">
              SING<span>TAIL</span>
            </span>
          </div>

          <div className="titlebar-center">
            <button
              type="button"
              className="cmdk-trigger"
              data-testid="btn-open-cmdk"
              onClick={() => setCmdkOpen(true)}
            >
              <span>⌕ 搜索出口、规则…</span>
              <span className="font-mono-ui" style={{ fontSize: "10.5px" }}>
                Ctrl+K
              </span>
            </button>
          </div>

          <div className="titlebar-right">
            <div className="titlebar-tool-group">
              <button
                id="btn-toggle-theme"
                type="button"
                className="btn-hairline btn-sm font-mono-ui"
                data-testid="btn-toggle-theme"
                onClick={() =>
                  setTheme((prev) => (prev === "dark" ? "light" : "dark"))
                }
              >
                {theme === "dark" ? "◐ 暗色" : "◑ 亮色"}
              </button>
            </div>

            <div className="win-controls" aria-label="窗口控制">
              <button
                type="button"
                className="win-ctrl-btn"
                aria-label="最小化"
                onClick={handleWindowMinimize}
              >
                <svg
                  width="10"
                  height="10"
                  viewBox="0 0 10 10"
                  stroke="currentColor"
                  strokeWidth="1.2"
                  aria-hidden="true"
                >
                  <path d="M1 5h8" />
                </svg>
              </button>
              <button
                type="button"
                className="win-ctrl-btn"
                aria-label="最大化"
                onClick={handleWindowMaximize}
              >
                <svg
                  width="10"
                  height="10"
                  viewBox="0 0 10 10"
                  fill="none"
                  stroke="currentColor"
                  strokeWidth="1.2"
                  aria-hidden="true"
                >
                  <rect x="1.5" y="1.5" width="7" height="7" />
                </svg>
              </button>
              <button
                type="button"
                className="win-ctrl-btn is-close"
                aria-label="关闭"
                onClick={handleWindowClose}
              >
                <svg
                  width="10"
                  height="10"
                  viewBox="0 0 10 10"
                  stroke="currentColor"
                  strokeWidth="1.2"
                  aria-hidden="true"
                >
                  <path d="M1.5 1.5l7 7M8.5 1.5l-7 7" />
                </svg>
              </button>
            </div>
          </div>
        </header>

        <div className="window-body">
          <aside id="sidebar-rail" className="sidebar-rail">
            <div className="rail-engine-box">
              <div className="engine-top-row">
                <div className="engine-status-label" data-testid="tun-status-label">
                  <span className={tunStatus.dotClass} />
                  <span>{tunStatus.label}</span>
                </div>
                <SharpSwitch
                  checked={Boolean(snapshot?.tunEnabled)}
                  onToggle={() => void handleToggleTun()}
                  disabled={!snapshot}
                  pending={tunStatus.pending}
                  ariaLabel="总开关"
                  testId="switch-master-tun"
                />
              </div>

              <div
                className="mode-seg-group is-two-col"
                role="group"
                aria-label="接入模式"
              >
                {SIDEBAR_PROXY_MODE_OPTIONS.map((opt) => (
                  <button
                    key={opt.value}
                    type="button"
                    disabled={!snapshot || savingSettings || tunStatus.pending}
                    className={`mode-seg-btn ${activeProxyMode === opt.value ? "is-active" : ""}`}
                    data-testid={`sidebar-proxy-mode-${opt.value}`}
                    onClick={() => handleChangeProxyMode(opt.value)}
                  >
                    {opt.label}
                  </button>
                ))}
              </div>

              <div className="mode-seg-group" role="group" aria-label="分流模式">
                {MODES.map((m) => (
                  <button
                    key={m.id}
                    type="button"
                    disabled={!snapshot}
                    className={`mode-seg-btn ${snapshot?.routingMode === m.id ? "is-active" : ""}`}
                    onClick={() => handleSetMode(m.id)}
                  >
                    {m.label}
                  </button>
                ))}
              </div>

              <div className="engine-exit-mini">
                <div
                  style={{
                    display: "flex",
                    alignItems: "center",
                    justifyContent: "space-between",
                    gap: 4,
                  }}
                >
                  <span
                    className="truncate"
                    style={{
                      fontSize: "12.5px",
                      fontWeight: 600,
                      color: "var(--text-primary)",
                    }}
                  >
                    {activeExit?.label ?? "—"}
                  </span>
                  <span
                    className="font-mono-ui"
                    style={{
                      fontSize: "10.5px",
                      color: "var(--accent-text)",
                      flexShrink: 0,
                    }}
                  >
                    {activeExit ? `${activeExit.latencyMs} ms` : "—"}
                  </span>
                </div>
                <div
                  className="font-mono-ui truncate"
                  style={{ fontSize: 11, color: "var(--text-muted)" }}
                >
                  {activeExit
                    ? (activeExit.publicIp && activeExit.publicIp !== "-"
                        ? activeExit.publicIp
                        : activeExit.endpoint || activeExit.tailscaleIp) || "—"
                    : "—"}
                </div>
              </div>
            </div>

            <nav className="rail-nav" aria-label="主导航">
              {navItems.map((item) => (
                <button
                  key={item.id}
                  type="button"
                  className={`rail-nav-btn ${activeView === item.id ? "is-active" : ""}`}
                  data-testid={`nav-${item.id}`}
                  onClick={() => setActiveView(item.id)}
                >
                  <span className="rail-nav-left">
                    {renderNavIcon(item.id)}
                    <span className="truncate">{item.label}</span>
                  </span>
                  <span className="rail-count">{item.count}</span>
                </button>
              ))}
            </nav>
          </aside>

          <main id="workspace-main" className="workspace-main">
            {!snapshot ? (
              <div className="empty-box">
                <div>{loadError ? loadError : "正在连接守护服务…"}</div>
                {loadError && (
                  <button
                    type="button"
                    className="btn-hairline"
                    onClick={() => void loadSnapshot(trafficPeriod)}
                  >
                    重试
                  </button>
                )}
              </div>
            ) : activeView === "overview" ? (
              <OverviewView
                theme={theme}
                tunEnabled={snapshot.tunEnabled}
                proxyMode={activeProxyMode}
                privileged={snapshot.privileged !== false}
                coreAvailable={snapshot.coreAvailable}
                activeExitId={snapshot.activeExitId}
                verifyingExitId={snapshot.verifyingExitId}
                bannerNotice={snapshot.bannerNotice}
                orgs={snapshot.orgs}
                cfRelays={snapshot.cfRelays ?? []}
                exitNodes={snapshot.exitNodes}
                connectionsCount={snapshot.connections.length}
                traffic={snapshot.traffic}
                trafficPeriod={trafficPeriod}
                exitTransport={snapshot.settings.exitTransport || "auto"}
                savingSettings={savingSettings}
                pinging={pinging}
                onChangePeriod={handleChangePeriod}
                onChangeExitTransport={handleChangeExitTransport}
                onSwitchExit={(id) => void handleSwitchExit(id)}
                onPingNodes={handlePingNodes}
                onElevatePrivilege={handleElevatePrivilege}
                onDismissBanner={handleDismissBanner}
                onOpenModal={openModal}
              />
            ) : activeView === "rules" ? (
              <RulesView
                rules={snapshot.rules}
                activeExitLabel={activeExit?.label ?? "出口"}
                onToggleRule={handleToggleRule}
                onMoveRule={handleMoveRule}
                onDeleteRule={handleDeleteRule}
                onOpenModal={setActiveModal}
              />
            ) : activeView === "providers" ? (
              <ProvidersView
                providers={snapshot.providers}
                refreshing={refreshingProviders}
                onRefreshAll={handleRefreshProviders}
                onOpenModal={setActiveModal}
              />
            ) : activeView === "connections" ? (
              <ConnectionsView
                connections={snapshot.connections}
                activeExitLabel={activeExit?.label ?? "出口"}
                paused={connPaused}
                onTogglePause={() => setConnPaused((prev) => !prev)}
                onQuickRule={handleQuickRule}
              />
            ) : (
              <SettingsView
                orgs={snapshot.orgs}
                cfRelays={snapshot.cfRelays ?? []}
                exitNodes={snapshot.exitNodes}
                rules={snapshot.rules}
                settings={snapshot.settings}
                savingSettings={savingSettings}
                coreAvailable={snapshot.coreAvailable}
                coreVersion={snapshot.coreVersion}
                onSyncOrg={handleSyncOrg}
                onRemoveOrg={handleRemoveOrg}
                onDeleteCFRelay={handleDeleteCFRelay}
                onUpdateSettings={handleUpdateSettings}
                onOpenModal={openModal}
                onToast={showToast}
              />
            )}
          </main>
        </div>
      </div>

      <Modals
        activeModal={activeModal}
        runningApps={snapshot?.runningApps ?? []}
        onClose={() => setActiveModal(null)}
        onAddRule={handleAddRule}
        onImportRules={handleImportRules}
        onStartOrgLogin={handleStartOrgLogin}
        onPollOrgLogin={handlePollOrgLogin}
        onImportOrgDir={handleImportOrgDir}
        onOrgAuthenticated={handleOrgAuthenticated}
        onOpenExternalUrl={handleOpenExternalUrl}
        onAddProvider={handleAddProvider}
        onFetchExport={handleFetchExport}
        onToast={showToast}
      />

      <CFRelayModals
        activeModal={activeModal}
        cfRelays={snapshot?.cfRelays ?? []}
        editingNodeId={cfModalNodeId}
        initialImportTab={cfModalImportTab}
        defaultOptimizeSourceUrl={snapshot?.settings.cfOptimizeSourceUrl}
        onClose={() => setActiveModal(null)}
        onOpenModal={openModal}
        onSaveNode={handleSaveCFRelay}
        onImportNodes={handleImportCFRelays}
        onSnapshotUpdated={(snap) => mergeSnapshot(snap, true)}
        onToast={showToast}
      />

      <CmdkPalette
        open={cmdkOpen}
        exitNodes={snapshot?.exitNodes ?? []}
        onClose={() => setCmdkOpen(false)}
        onSelectExit={(id) => void handleSwitchExit(id)}
        onSelectView={setActiveView}
        onOpenModal={(modal) => openModal(modal)}
      />

      <div id="toast-stack" className="toast-stack" aria-live="polite">
        {toast && (
          <div
            key={toast.id}
            className={`toast-item${toast.isError ? " is-error" : ""}`}
          >
            {toast.message}
          </div>
        )}
      </div>
    </>
  );
}

export default App;
