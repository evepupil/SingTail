import type { ExitTransportMode, Rule, TunStack } from "../types/contract";

export const TUN_MTU_MIN = 1280;
export const TUN_MTU_MAX = 1500;
export const TUN_MTU_PRESETS: readonly number[] = [1280, 1400, 1420, 1500];

export const SNIFF_TIMEOUT_MIN = 0;
export const SNIFF_TIMEOUT_MAX = 2000;
export const SNIFF_TIMEOUT_PRESETS: ReadonlyArray<{
  value: number;
  label: string;
}> = [
  { value: 0, label: "关闭" },
  { value: 150, label: "150 ms" },
  { value: 300, label: "300 ms" },
  { value: 500, label: "500 ms" },
];

export const TUN_STACK_OPTIONS: ReadonlyArray<{
  value: TunStack;
  label: string;
}> = [
  { value: "mixed", label: "mixed" },
  { value: "system", label: "system" },
  { value: "gvisor", label: "gvisor" },
];

export const EXIT_TRANSPORT_OPTIONS: ReadonlyArray<{
  value: ExitTransportMode;
  label: string;
}> = [
  { value: "auto", label: "双栈" },
  { value: "ipv6", label: "仅 IPv6" },
  { value: "ipv4", label: "仅 IPv4" },
];

export interface DnsPreset {
  id: string;
  label: string;
  value: string;
}

export const CN_DNS_PRESETS: readonly DnsPreset[] = [
  { id: "ali-doh", label: "阿里 DoH", value: "https://223.5.5.5/dns-query" },
  { id: "ali-doh-v6", label: "阿里 DoH (IPv6)", value: "https://[2400:3200::1]/dns-query" },
  { id: "tx-doh", label: "腾讯 DoH", value: "https://doh.pub/dns-query" },
  { id: "ali-udp", label: "阿里 UDP", value: "223.5.5.5" },
  { id: "tx-udp", label: "腾讯 UDP", value: "119.29.29.29" },
];

export const PROXY_DNS_PRESETS: readonly DnsPreset[] = [
  { id: "cf-doh", label: "Cloudflare DoH", value: "https://1.1.1.1/dns-query" },
  { id: "gg-doh", label: "Google DoH", value: "https://8.8.8.8/dns-query" },
  { id: "cf-dot", label: "Cloudflare DoT", value: "tls://1.1.1.1" },
  { id: "cf-udp", label: "Cloudflare UDP", value: "1.1.1.1" },
  { id: "gg-udp", label: "Google UDP", value: "8.8.8.8" },
];

export function matchDnsPresetValue(
  current: string,
  presets: readonly DnsPreset[],
): string {
  const normalized = current.trim();
  const found = presets.find((p) => p.value === normalized);
  return found ? found.value : "__custom__";
}

export function parseCidrInput(raw: string): string[] {
  const seen = new Set<string>();
  const result: string[] = [];
  for (const part of raw.split(/[\s,，;；]+/)) {
    const trimmed = part.trim();
    if (!trimmed) {
      continue;
    }
    const key = trimmed.toLowerCase();
    if (seen.has(key)) {
      continue;
    }
    seen.add(key);
    result.push(trimmed);
  }
  return result;
}

export function formatCidrList(cidrs: readonly string[] | undefined): string {
  if (!cidrs || cidrs.length === 0) {
    return "";
  }
  return cidrs.join(", ");
}

export function sameStringArray(
  a: readonly string[] | undefined,
  b: readonly string[] | undefined,
): boolean {
  const left = a ?? [];
  const right = b ?? [];
  if (left.length !== right.length) {
    return false;
  }
  return left.every((item, idx) => item === right[idx]);
}

export function parseBoundedInt(
  raw: string,
  min: number,
  max: number,
): number | null {
  const trimmed = raw.trim();
  if (!/^\d+$/.test(trimmed)) {
    return null;
  }
  const value = Number.parseInt(trimmed, 10);
  if (!Number.isSafeInteger(value) || value < min || value > max) {
    return null;
  }
  return value;
}

export function countEnabledProcessRules(rules: readonly Rule[]): number {
  let count = 0;
  for (const r of rules) {
    if (r.enabled && !r.locked && r.type === "PROCESS-NAME") {
      count += 1;
    }
  }
  return count;
}
