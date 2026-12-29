import { describe, expect, it } from "vitest";
import type { Rule } from "../types/contract";
import {
  CN_DNS_PRESETS,
  PROXY_DNS_PRESETS,
  countEnabledProcessRules,
  formatCidrList,
  formatMixedProxyAddr,
  matchDnsPresetValue,
  parseBoundedInt,
  parseCidrInput,
  parseMixedPort,
  sameStringArray,
} from "./networkSettings";

describe("networkSettings helpers", () => {
  it("parses, trims, and deduplicates CIDR input across separators", () => {
    expect(
      parseCidrInput(" 192.168.50.0/24, 10.20.0.0/16\n192.168.50.0/24；172.30.0.0/16 "),
    ).toEqual(["192.168.50.0/24", "10.20.0.0/16", "172.30.0.0/16"]);
    expect(parseCidrInput("   ")).toEqual([]);
  });

  it("formats CIDR list and compares arrays safely", () => {
    expect(formatCidrList(["192.168.1.0/24", "10.0.0.0/8"])).toBe(
      "192.168.1.0/24, 10.0.0.0/8",
    );
    expect(formatCidrList(undefined)).toBe("");
    expect(sameStringArray(["a"], ["a"])).toBe(true);
    expect(sameStringArray(["a"], ["b"])).toBe(false);
    expect(sameStringArray(undefined, [])).toBe(true);
  });

  it("validates bounded integers for MTU and sniff timeout", () => {
    expect(parseBoundedInt("1400", 1280, 1500)).toBe(1400);
    expect(parseBoundedInt("0", 0, 2000)).toBe(0);
    expect(parseBoundedInt("1279", 1280, 1500)).toBeNull();
    expect(parseBoundedInt("1501", 1280, 1500)).toBeNull();
    expect(parseBoundedInt("-1", 0, 2000)).toBeNull();
    expect(parseBoundedInt("150ms", 0, 2000)).toBeNull();
  });

  it("validates custom mixed proxy port and formats loopback address", () => {
    expect(parseMixedPort("17899")).toEqual({ port: 17899 });
    expect(parseMixedPort("18900")).toEqual({ port: 18900 });
    expect(parseMixedPort("80").port).toBeNull();
    expect(parseMixedPort("70000").port).toBeNull();
    expect(parseMixedPort("4189").port).toBeNull();
    expect(parseMixedPort("19090").port).toBeNull();
    expect(parseMixedPort("abc").port).toBeNull();
    expect(formatMixedProxyAddr(18900)).toBe("127.0.0.1:18900");
    expect(formatMixedProxyAddr(0)).toBe("127.0.0.1:17899");
    expect(formatMixedProxyAddr(undefined)).toBe("127.0.0.1:17899");
  });

  it("matches known DNS presets or falls back to custom", () => {
    expect(matchDnsPresetValue("https://223.5.5.5/dns-query", CN_DNS_PRESETS)).toBe(
      "https://223.5.5.5/dns-query",
    );
    expect(matchDnsPresetValue("https://[2400:3200::1]/dns-query", CN_DNS_PRESETS)).toBe(
      "https://[2400:3200::1]/dns-query",
    );
    expect(matchDnsPresetValue("https://dns.alidns.com/dns-query", CN_DNS_PRESETS)).toBe(
      "__custom__",
    );
    expect(matchDnsPresetValue("https://8.8.8.8/dns-query", PROXY_DNS_PRESETS)).toBe(
      "https://8.8.8.8/dns-query",
    );
  });

  it("counts only enabled user PROCESS-NAME rules", () => {
    const rules: Rule[] = [
      {
        id: "builtin-head-1",
        type: "PROCESS-NAME",
        payload: "tailscaled.exe",
        action: "DIRECT",
        hits: 0,
        enabled: true,
        locked: true,
      },
      {
        id: "preset-1",
        type: "PROCESS-NAME",
        payload: "YuanShen.exe",
        action: "DIRECT",
        hits: 0,
        enabled: true,
        locked: false,
      },
      {
        id: "preset-2",
        type: "PROCESS-NAME",
        payload: "cloudflared.exe",
        action: "DIRECT",
        hits: 0,
        enabled: false,
        locked: false,
      },
      {
        id: "preset-4",
        type: "DOMAIN-SUFFIX",
        payload: "openai.com",
        action: "EXIT",
        hits: 0,
        enabled: true,
        locked: false,
      },
    ];
    expect(countEnabledProcessRules(rules)).toBe(1);
  });
});
