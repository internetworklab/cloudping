import { afterEach, describe, expect, it } from "vitest";
import { RouteQueryType } from "../../apis/types";
import {
  defaultDNSOptions,
  defaultDraft,
  defaultProbeOptions,
  loadDraft,
  sanitizeDraft,
  saveDraft,
  type ComposerDraft,
} from "../draft";

const stored: ComposerDraft = {
  tool: "ping",
  sources: ["source-a"],
  options: { ...defaultProbeOptions, protocol: "tcp", count: "8", continuous: true },
  dns: defaultDNSOptions,
  ipProviders: ["db-ip"],
  routeType: RouteQueryType.Origin_ASN,
};

describe("sanitizeDraft", () => {
  it("keeps a valid stored draft", () => {
    expect(sanitizeDraft(stored)).toEqual(stored);
  });

  it("returns the defaults for anything that is not an object", () => {
    for (const value of [null, undefined, "tcp", 7, []]) {
      expect(sanitizeDraft(value)).toEqual(defaultDraft);
    }
  });

  it("replaces unknown tools, protocols, option values and route types", () => {
    expect(sanitizeDraft({
      tool: "tcp-ping",
      sources: "source-a",
      options: { protocol: "sctp", ipVersion: "v5", count: 8, continuous: "yes", intervalMS: null, timeoutMS: 3000, firstTTL: "1", maxHops: "30" },
      ipProviders: { name: "db-ip" },
      routeType: "bogus",
    })).toEqual({
      ...defaultDraft,
      options: { ...defaultProbeOptions, timeoutMS: "3000", firstTTL: "1", maxHops: "30" },
    });
  });

  it("keeps only string source and provider names", () => {
    expect(sanitizeDraft({ sources: ["source-a", 7, null], ipProviders: ["db-ip", false] })).toMatchObject({
      sources: ["source-a"],
      ipProviders: ["db-ip"],
    });
  });

  it("drops TCP from a stored Traceroute draft", () => {
    expect(sanitizeDraft({ tool: "traceroute", options: { protocol: "tcp" } })).toMatchObject({
      tool: "traceroute",
      options: { protocol: "icmp" },
    });
    expect(sanitizeDraft({ tool: "ping", options: { protocol: "tcp" } })).toMatchObject({ options: { protocol: "tcp" } });
  });

  it("keeps a DNS draft with its own query type, transport and resolvers", () => {
    const dns: ComposerDraft = {
      ...defaultDraft,
      tool: "dns",
      dns: { queryType: "mx", transport: "tls", resolvers: "1.1.1.1 dns.google" },
    };
    expect(sanitizeDraft(dns)).toEqual(dns);
  });

  it("never lets a DNS draft inherit continuous probes, an L4 protocol, TTL ranges or an IP preference", () => {
    expect(sanitizeDraft({
      tool: "dns",
      options: { protocol: "tcp", ipVersion: "v6", continuous: true, count: "8", intervalMS: "500", timeoutMS: "2500", firstTTL: "3", maxHops: "9" },
    })).toEqual({
      ...defaultDraft,
      tool: "dns",
      // Only the bounded parameters DNS shares with Ping survive.
      options: { ...defaultProbeOptions, count: "8", intervalMS: "500", timeoutMS: "2500" },
    });
  });

  it("defaults a DNS draft to plain UDP and A records and repairs unknown values", () => {
    expect(sanitizeDraft({ tool: "dns" }).dns).toEqual(defaultDNSOptions);
    expect(sanitizeDraft({ tool: "dns", dns: { queryType: "any", transport: "quic", resolvers: 7 } }).dns).toEqual(defaultDNSOptions);
    expect(sanitizeDraft({ tool: "dns", dns: { queryType: "txt", transport: "http/3", resolvers: "https://1.1.1.1/dns-query" } }).dns).toEqual({
      queryType: "txt",
      transport: "http/3",
      resolvers: "https://1.1.1.1/dns-query",
    });
  });
});

describe("loadDraft and saveDraft", () => {
  const original = Reflect.get(globalThis, "window");
  const values = new Map<string, string>();
  const storage = {
    getItem: (key: string) => values.get(key) ?? null,
    setItem: (key: string, value: string) => { values.set(key, value); },
  };

  afterEach(() => {
    values.clear();
    if (original === undefined) Reflect.deleteProperty(globalThis, "window");
    else Reflect.set(globalThis, "window", original);
  });

  const withWindow = () => Reflect.set(globalThis, "window", { localStorage: storage });

  it("returns the defaults without a window or a stored draft", () => {
    Reflect.deleteProperty(globalThis, "window");
    expect(loadDraft()).toBe(defaultDraft);
    withWindow();
    expect(loadDraft()).toBe(defaultDraft);
  });

  it("round-trips a TCP draft", () => {
    withWindow();
    saveDraft(stored);
    expect(loadDraft()).toEqual(stored);
  });

  it("sanitizes a tampered stored draft and survives corrupt JSON", () => {
    withWindow();
    values.set("cloudping.composer.v2", JSON.stringify({ tool: "traceroute", options: { protocol: "tcp" }, sources: [1, "source-b"] }));
    expect(loadDraft()).toMatchObject({ tool: "traceroute", sources: ["source-b"], options: { protocol: "icmp" } });
    values.set("cloudping.composer.v2", "{not json");
    expect(loadDraft()).toBe(defaultDraft);
  });

  it("restores a draft stored before DNS existed", () => {
    withWindow();
    values.set("cloudping.composer.v2", JSON.stringify({ tool: "ping", sources: ["source-a"], options: { protocol: "udp" } }));
    expect(loadDraft()).toEqual({
      ...defaultDraft,
      sources: ["source-a"],
      options: { ...defaultProbeOptions, protocol: "udp" },
    });
  });
});
