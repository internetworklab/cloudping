import { defaultRouteQueryType, RouteQueryType } from "../apis/types";
import { DNS_QUERY_TYPES, DNS_TRANSPORTS } from "../apis/task-request";
import type { DNSQueryType, DNSTransport, ProbeTransport } from "../apis/task-types";

// Composer state that survives reloads. Targets are intentionally not kept:
// after a run the result is on screen and the field is ready for the next idea.

export type Tool = "ping" | "traceroute" | "dns" | "ip" | "route";

export interface ProbeOptions {
  protocol: ProbeTransport;
  ipVersion: "any" | "v4" | "v6";
  count: string;
  continuous: boolean;
  intervalMS: string;
  timeoutMS: string;
  firstTTL: string;
  maxHops: string;
}

export const defaultProbeOptions: ProbeOptions = {
  protocol: "icmp",
  ipVersion: "any",
  count: "4",
  continuous: false,
  intervalMS: "1000",
  timeoutMS: "3000",
  firstTTL: "1",
  maxHops: "30",
};

export interface DNSOptions {
  queryType: DNSQueryType;
  transport: DNSTransport;
  /** Raw resolver text: one entry per line or comma, optionally "address server_name". */
  resolvers: string;
}

// Plain UDP and A records are the defaults; DoT and DoH are only ever chosen explicitly.
export const defaultDNSOptions: DNSOptions = {
  queryType: "a",
  transport: "udp",
  resolvers: "",
};

export interface ComposerDraft {
  tool: Tool;
  /** null means every capable location. */
  sources: string[] | null;
  options: ProbeOptions;
  dns: DNSOptions;
  /** null means every IP information provider. */
  ipProviders: string[] | null;
  routeType: RouteQueryType;
}

export const defaultDraft: ComposerDraft = {
  tool: "ping",
  sources: null,
  options: defaultProbeOptions,
  dns: defaultDNSOptions,
  ipProviders: null,
  routeType: defaultRouteQueryType,
};

const STORAGE_KEY = "cloudping.composer.v2";

const TOOLS: Tool[] = ["ping", "traceroute", "dns", "ip", "route"];
const TRANSPORTS: ProbeTransport[] = ["icmp", "udp", "tcp"];
const IP_VERSIONS: ProbeOptions["ipVersion"][] = ["any", "v4", "v6"];

function oneOf<T>(value: unknown, allowed: readonly T[], fallback: T): T {
  return allowed.includes(value as T) ? (value as T) : fallback;
}

function text(value: unknown, fallback: string): string {
  return typeof value === "string" ? value : fallback;
}

function names(value: unknown): string[] | null {
  return Array.isArray(value) ? value.filter((item): item is string => typeof item === "string") : null;
}

/** A DNS draft keeps only the bounded parameters DNS shares with Ping. */
function dnsSafeProbeOptions(options: ProbeOptions): ProbeOptions {
  return {
    ...options,
    protocol: defaultProbeOptions.protocol,
    ipVersion: defaultProbeOptions.ipVersion,
    continuous: false,
    firstTTL: defaultProbeOptions.firstTTL,
    maxHops: defaultProbeOptions.maxHops,
  };
}

/** Rebuilds a stored draft field by field, so outdated or tampered values never reach a request. */
export function sanitizeDraft(parsed: unknown): ComposerDraft {
  if (!parsed || typeof parsed !== "object") return defaultDraft;
  const stored = parsed as Record<string, unknown>;
  const options = (stored.options && typeof stored.options === "object" ? stored.options : {}) as Record<string, unknown>;
  const dns = (stored.dns && typeof stored.dns === "object" ? stored.dns : {}) as Record<string, unknown>;
  const tool = oneOf(stored.tool, TOOLS, defaultDraft.tool);
  const protocol = oneOf(options.protocol, TRANSPORTS, defaultProbeOptions.protocol);
  const probeOptions: ProbeOptions = {
    // Traceroute has no TCP mode.
    protocol: tool === "traceroute" && protocol === "tcp" ? "icmp" : protocol,
    ipVersion: oneOf(options.ipVersion, IP_VERSIONS, defaultProbeOptions.ipVersion),
    count: text(options.count, defaultProbeOptions.count),
    continuous: typeof options.continuous === "boolean" ? options.continuous : defaultProbeOptions.continuous,
    intervalMS: text(options.intervalMS, defaultProbeOptions.intervalMS),
    timeoutMS: text(options.timeoutMS, defaultProbeOptions.timeoutMS),
    firstTTL: text(options.firstTTL, defaultProbeOptions.firstTTL),
    maxHops: text(options.maxHops, defaultProbeOptions.maxHops),
  };
  return {
    tool,
    sources: names(stored.sources),
    // DNS never inherits continuous probes, an L4 protocol, TTL ranges or an IP preference.
    options: tool === "dns" ? dnsSafeProbeOptions(probeOptions) : probeOptions,
    dns: {
      queryType: oneOf(dns.queryType, DNS_QUERY_TYPES, defaultDNSOptions.queryType),
      // A stored transport is only kept when it is one the Hub accepts; UDP stays the default.
      transport: oneOf(dns.transport, DNS_TRANSPORTS, defaultDNSOptions.transport),
      resolvers: text(dns.resolvers, defaultDNSOptions.resolvers),
    },
    ipProviders: names(stored.ipProviders),
    routeType: oneOf(stored.routeType, Object.values(RouteQueryType), defaultRouteQueryType),
  };
}

export function loadDraft(): ComposerDraft {
  if (typeof window === "undefined") return defaultDraft;
  try {
    const raw = window.localStorage.getItem(STORAGE_KEY);
    if (!raw) return defaultDraft;
    return sanitizeDraft(JSON.parse(raw));
  } catch {
    return defaultDraft;
  }
}

export function saveDraft(draft: ComposerDraft): void {
  if (typeof window === "undefined") return;
  try {
    window.localStorage.setItem(STORAGE_KEY, JSON.stringify(draft));
  } catch {
    // Private mode or a full quota: the draft is a convenience, not a requirement.
  }
}
