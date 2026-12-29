> - **模块定位**：核心业务层 — 管理内置 Cloudflare 中转出口节点（VLESS / Trojan + WebSocket / HTTPUpgrade + TLS）、双栈（IPv4/IPv6）两阶段智能优选引擎，以及与 Clash Verge / Mihomo、标准分享链接、`sing-box` 的跨平台配置导入导出
> - **对应代码**：`internal/cfrelay/`
> - **所属里程碑**：[M8](../roadmap.md#m8内置-cf-中转一等公民出口双栈智能优选与跨平台兼容)
> - **上游架构**：[架构设计.md](../架构设计.md#2-架构分层表)
> - **当前状态**：已完成
> - **最近更新**：2026-12-29

# 模块设计：CF 中转出口与双栈智能优选引擎

## 1. 职责与边界

- **负责的事**：
  1. CF 中转节点管理（`internal/cfrelay/store.go`）：维护本地 CF 中转节点的增删改查、参数规范化校验、双栈（IPv4 / IPv6）连接地址解析，以及将 CF 中转节点映射为统一的 `ExitNode`（作为一等公民出口进入总览与选择器）。
  2. 跨平台配置编解码（`internal/cfrelay/codec.go`）：
     - 导入：自动识别并解析标准分享链接（`vless://`、`trojan://`，含 Base64 批量订阅文本）、Clash Verge / Mihomo YAML 节点清单（支持块样式与行内 `{}` 样式，支持 `v2ray-http-upgrade`、`servername`/`sni`、`client-fingerprint`、`ip-version`）、以及 `sing-box` JSON 出口片段。
     - 导出：按单节点或全量节点导出为 Clash Verge / Mihomo YAML、标准分享链接（自动规范包裹 IPv6 方括号）或 `sing-box` JSON，并支持导出当前生效地址、IPv4 版、IPv6 版及双栈双节点版。
  3. 双栈两阶段智能优选引擎（`internal/cfrelay/optimizer.go`）：
     - 多源候选池：内置 Cloudflare 官方 IPv4/IPv6 网段抽样、公共优选域名 DNS 解析与第三方在线优选 API/纯文本/CSV 拉取、以及用户自定义候选 IP/域名列表。
     - 两阶段真实测速：第一阶段并发直连执行 TLS 443 真实握手与 `/cdn-cgi/trace` 机房三字码（Colo）探测；第二阶段对延迟最低的候选集执行目标域名 SNI 握手校验与轻量下载速率测试，按连通性与综合速度排序返回最优 IPv4 与最优 IPv6。
- **不负责的事**：不直接启动 `sing-box` 进程，也不暴露 HTTP 路由，由 `internal/engine` 与 `internal/daemon` 编排调用。

## 2. 结构与数据流

- `internal/cfrelay/store.go`：`Manager` 状态管理、`ValidateAndNormalize`、`ResolveTargetAddress`（联动全局 `双栈 / 仅 IPv6 / 仅 IPv4` 与单节点偏好）、`ToExitNode`。
- `internal/cfrelay/codec.go`：`ParseImportText`（多格式自动识别导入）与 `ExportNodes`（Clash Verge YAML / URI / `sing-box` JSON 导出）。
- `internal/cfrelay/optimizer.go`：`Optimizer`（可注入拨号器与在线拉取器以便单测）、内置 CF 官方 IPv4/IPv6 CIDR 抽样器、在线优选源解析器、两阶段 TLS+吞吐测速与机房中文地名映射。
- `internal/cfrelay/cfrelay_test.go`：覆盖 CRUD、双栈地址解析、Clash/URI/sing-box 往返编解码与双栈两阶段优选算法的核心单元测试。

## 3. 关键决策

- **一等公民出口模型**：CF 中转节点以保留虚拟分组 `cf-relay`（显示名「CF 中转」）映射为标准 `ExitNode`，天然复用首页出口列表、搜索面板、托盘切换、公网 IP 核验回滚与 SQLite 按节点/按分组流量统计；且即使未登录任何 Tailscale 组织，也可独立开启代理。
- **双栈分离存储与全局联动**：单条 CF 节点同时保存 `preferredIpv4` 与 `preferredIpv6`（均支持填具体 IP 或优选域名），随首页/设置页的 `双栈 / 仅 IPv6 / 仅 IPv4` 切换自动择优，且不触发 Tailscale 专用的 UDP 防火墙守卫。
- **跨平台最大公约数映射**：针对 `httpupgrade` 在 `sing-box` 与 Clash Verge（Mihomo）中的语法差异，在编解码层自动互转（`transport.type: "httpupgrade"` ↔ `network: ws` + `ws-opts.v2ray-http-upgrade: true`），确保导出配置零手改直接可用。
- **脱敏导出零泄漏**：导出常规脱敏配置（`/api/export`）时绝不带出节点的 UUID 与密码；仅在用户主动打开节点专属跨平台导出面板时输出可用凭据。

## 4. 当前实现

- `internal/cfrelay/store.go`：实现线程安全 `Manager`（增删改查、批量导入、优选结果与公网 IP/延迟写回）、严格字段规范化校验（防止 IPv4/IPv6 误填错位、补齐端口/路径/uTLS 指纹）、双栈目标解析器 `ResolveTargetAddress`（联动全局 `双栈 / 仅 IPv6 / 仅 IPv4` 与单节点偏好）、`?ed=` 早期数据参数拆分以及一等公民 `ExitNode` 映射（归属虚拟分组 `cf-relay` / 「CF 中转」）。
- `internal/cfrelay/codec.go`：实现零外部依赖多格式导入导出引擎——导入支持 `vless://` / `trojan://` 分享链接（含 Base64 批量订阅）、Clash Verge / Mihomo 块级与行内 `{}` YAML、以及 `sing-box` JSON；导出支持 Clash Verge YAML（自动将 `httpupgrade` 转为 `network: ws` + `ws-opts.v2ray-http-upgrade: true`、VLESS 输出 `servername`、Trojan 输出 `sni` 并附带 `client-fingerprint` 与 `ip-version`）、标准分享链接（自动包裹 IPv6 方括号）与 `sing-box` JSON，支持「当前生效 / IPv4 / IPv6 / IPv4+IPv6 双节点」四档导出。
- `internal/cfrelay/optimizer.go`：实现直连本机物理网络（绕过系统代理环境变量）的双栈两阶段优选引擎——支持内置 Cloudflare 官方 IPv4/IPv6 网段抽样、社区公共优选域名池实时解析复测、第三方在线优选接口（自动提取 JSON / CSV / HTML / 纯文本候选并支持不可达自动回退官方段）及自定义候选列表；阶段一并发执行 TLS 443 真实握手与 `/cdn-cgi/trace` 机房三字码识别，阶段二对延迟靠前候选执行目标 SNI 握手复核与轻量吞吐下载测速并综合打分排序，返回最优 IPv4 与最优 IPv6。
- `internal/cfrelay/cfrelay_test.go`：覆盖 CRUD 校验、双栈地址解析、早数据拆分、Clash/URI/Base64/sing-box 全格式往返兼容及两阶段优选排序单元测试。

## 5. 验证方式

```bash
go test -v -race ./internal/cfrelay/... ./internal/engine/... ./internal/daemon/...
```

## 6. 待扩展项

- 支持定时后台自动巡检优选 IP 并在当前优选节点延迟劣化时一键提醒切换。

## 7. 改动历史

| 日期 | 说明 |
|---|---|
| 2026-12-29 | 初始化 `M8` 模块设计文档 |
| 2026-12-29 | 完成 `internal/cfrelay` 存储管理、跨平台编解码器（Clash Verge / 分享链接 / `sing-box`）与双栈两阶段优选引擎及全量单测 |
