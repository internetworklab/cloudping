import { isValid as isValidIP, parse as parseIP } from "ipaddr.js";
import type { DNSQueryType, DNSTransport, ProbeTaskKind, ProbeTransport, TaskSpec } from "./task-types";

export const DNS_QUERY_TYPES: DNSQueryType[] = ["a", "aaaa", "cname", "mx", "ns", "ptr", "txt"];
export const DNS_TRANSPORTS: DNSTransport[] = ["udp", "tcp", "tls", "http/2", "http/3"];

/** The Task API rejects more than 256 source/target cells, DNS fan-out included. */
export const MAX_TASK_CELLS = 256;

export interface DNSResolverInput {
  address: string;
  /** Only meaningful for TLS, HTTP/2 and HTTP/3. */
  serverName?: string;
}

export interface ProbeTaskDraft {
  kind: ProbeTaskKind;
  sources: string[];
  targetsInput: string;
  count: string;
  intervalMS: string;
  packetTimeoutMS: string;
  l4PacketType: ProbeTransport;
  ipPreference: "any" | "v4" | "v6";
  firstTTL: string;
  maxHops: string;
  dnsQueryType: DNSQueryType;
  dnsTransport: DNSTransport;
  /** Raw resolver text: one entry per line or comma, optionally "address server_name". */
  dnsResolvers: string;
}

export interface CreateTaskRequest {
  kind: ProbeTaskKind;
  spec: TaskSpec;
  client: { name: "web" };
}

export const initialProbeTaskDraft: ProbeTaskDraft = {
  kind: "ping",
  sources: [],
  targetsInput: "",
  count: "4",
  intervalMS: "1000",
  packetTimeoutMS: "3000",
  l4PacketType: "icmp",
  ipPreference: "any",
  firstTTL: "1",
  maxHops: "30",
  dnsQueryType: "a",
  dnsTransport: "udp",
  dnsResolvers: "",
};

export function withProbeTransport(draft: ProbeTaskDraft, transport: ProbeTransport): ProbeTaskDraft {
  if (draft.l4PacketType === transport) return draft;
  // Sources selected under the previous transport may not have the required capability.
  return { ...draft, l4PacketType: transport, sources: [] };
}

function integer(value: string, field: string, fallback?: number): number {
  const trimmed = value.trim();
  if (!trimmed && fallback !== undefined) return fallback;
  if (!/^-?\d+$/.test(trimmed)) throw new Error(`${field} must be an integer`);
  const parsed = Number(trimmed);
  if (!Number.isSafeInteger(parsed)) throw new Error(`${field} is outside the supported range`);
  return parsed;
}

function bounded(value: number, field: string, minimum: number, maximum: number): number {
  if (value < minimum || value > maximum) {
    throw new Error(`${field} must be between ${minimum} and ${maximum}`);
  }
  return value;
}

export function splitTargets(value: string): string[] {
  return Array.from(new Set(value.split(/[\n,]+/).map((target) => target.trim()).filter(Boolean)));
}

/** The Hub's hostname rule: dot-separated labels of letters, digits, '-' and '_'. */
function validHostname(host: string): boolean {
  const name = host.toLowerCase().replace(/\.$/, "");
  if (name.length === 0 || name.length > 253 || /[/:@[\]]/.test(name)) return false;
  return name.split(".").every((label) =>
    label.length > 0 && label.length <= 63 && !label.startsWith("-") && !label.endsWith("-") && /^[a-z0-9_-]+$/.test(label),
  );
}

// host:port, or [IPv6]:port. The unbracketed host may not contain a colon and
// neither form may contain stray brackets, exactly like the Hub's host/port split.
const TCP_TARGET = /^(\[[^[\]]*\]|[^:[\]]+):([^:]*)$/;

/** Why a target is not a valid TCP endpoint, or undefined when it is. */
export function tcpTargetProblem(target: string): string | undefined {
  const match = TCP_TARGET.exec(target);
  if (!match) return "use host:port or [IPv6]:port";
  const [, hostPart, portText] = match;
  if (portText === "") return "a port is required";
  if (!/^\d+$/.test(portText)) return "the port must be a decimal integer between 1 and 65535";
  const port = Number(portText);
  if (!Number.isSafeInteger(port) || port < 1 || port > 65_535) return "the port must be between 1 and 65535";
  if (hostPart.startsWith("[")) {
    const host = hostPart.slice(1, -1);
    if (!isValidIP(host) || parseIP(host).kind() !== "ipv6") return "brackets are only valid around an IPv6 address";
    return undefined;
  }
  if (!isValidIP(hostPart) && !validHostname(hostPart)) return "the host is neither a valid IP address nor hostname";
  return undefined;
}

/** Validate endpoint syntax shared by the form and the structured API request. */
export function validateProbeTargets(targets: string[], kind: ProbeTaskKind, transport: ProbeTransport): void {
  for (const target of targets) {
    if (transport === "tcp" && kind === "ping") {
      const problem = tcpTargetProblem(target);
      if (problem) throw new Error(`Invalid TCP target “${target}”: ${problem}`);
      continue;
    }
    if (isValidIP(target)) continue;
    const label = kind === "traceroute" ? "Traceroute" : transport.toUpperCase();
    if (target.startsWith("[") && target.endsWith("]") && isValidIP(target.slice(1, -1))) {
      throw new Error(`${label} target “${target}” must not be bracketed; only TCP Ping uses [IPv6]:port`);
    }
    // A bare, valid IP (including IPv6) has no explicit port. Any other colon
    // denotes the host:port form reserved for TCP Ping.
    if (target.includes(":")) {
      throw new Error(`${label} target “${target}” must not include a port; ports are only supported by TCP Ping`);
    }
  }
}

/** Sources need the base Ping capability plus the selected transport extension. */
export function sourceSupportsProbe(capabilities: string[], transport: ProbeTransport): boolean {
  return capabilities.includes("ping") && (transport === "icmp" || capabilities.includes(transport));
}

/** DNS needs its own capability; L4 Ping capabilities say nothing about it. */
export function sourceSupportsDNS(capabilities: string[]): boolean {
  return capabilities.includes("dns");
}

function portNumber(text: string): number | undefined {
  if (!/^\d+$/.test(text)) return undefined;
  const port = Number(text);
  return Number.isSafeInteger(port) ? port : undefined;
}

/** IP, IP:port or [IPv6]:port, exactly like the Hub's netip parsing order. */
function parseIPEndpoint(value: string): { address: string; port?: number } | undefined {
  // A bare IPv6 address may itself end in digits, so the whole string wins first.
  if (isValidIP(value)) return { address: value };
  const bracketed = /^\[([^\[\]]+)\]:(\d+)$/.exec(value);
  if (bracketed) {
    if (!isValidIP(bracketed[1]) || parseIP(bracketed[1]).kind() !== "ipv6") return undefined;
    return { address: bracketed[1], port: portNumber(bracketed[2]) };
  }
  const hostPort = /^([^:\[\]]+):(\d+)$/.exec(value);
  if (hostPort && isValidIP(hostPort[1])) return { address: hostPort[1], port: portNumber(hostPort[2]) };
  return undefined;
}

function dohProblem(address: string): string | undefined {
  let url: URL;
  try {
    url = new URL(address);
  } catch {
    return "must be an absolute HTTPS URL with an IP-literal host";
  }
  if (url.protocol !== "https:" || !url.hostname) return "must be an absolute HTTPS URL with an IP-literal host";
  if (url.username || url.password) return "must not include userinfo";
  if (url.hash) return "must not include a fragment";
  const host = url.hostname.startsWith("[") && url.hostname.endsWith("]") ? url.hostname.slice(1, -1) : url.hostname;
  if (!isValidIP(host)) return "the host must be an IP address literal";
  const port = url.port === "" ? 443 : portNumber(url.port);
  if (port === undefined || port < 1 || port > 65_535) return "the port must be between 1 and 65535";
  return undefined;
}

/** Why a resolver entry is not acceptable for this transport, or undefined when it is. */
export function dnsResolverProblem(resolver: DNSResolverInput, transport: DNSTransport): string | undefined {
  const address = resolver.address.trim();
  if (!address || address.length > 2048) return "must contain 1 to 2048 characters";
  const serverName = resolver.serverName?.trim().replace(/\.$/, "").toLowerCase() ?? "";
  const secure = transport === "tls" || transport === "http/2" || transport === "http/3";
  if (serverName) {
    if (!secure) return "a server name is only valid for TLS, HTTP/2 and HTTP/3";
    if (!validHostname(serverName)) return "the server name must be a valid hostname";
  }
  if (transport === "http/2" || transport === "http/3") return dohProblem(address);
  let value = address;
  if (/^tls:\/\//i.test(value)) {
    if (transport !== "tls") return "tls:// is only valid for DNS over TLS";
    value = value.slice("tls://".length);
  } else if (transport === "tls" && value.includes("://")) {
    return "the resolver scheme must be tls";
  }
  const endpoint = parseIPEndpoint(value);
  if (!endpoint) return "must use IP, IP:port or [IPv6]:port";
  if (endpoint.port !== undefined && (endpoint.port < 1 || endpoint.port > 65_535)) {
    return "the port must be between 1 and 65535";
  }
  return undefined;
}

function isReverseName(name: string): boolean {
  if (name.endsWith(".in-addr.arpa")) {
    const labels = name.slice(0, -".in-addr.arpa".length).split(".");
    return labels.length >= 1 && labels.length <= 4
      && labels.every((label) => /^\d{1,3}$/.test(label) && Number(label) <= 255);
  }
  if (name.endsWith(".ip6.arpa")) {
    const labels = name.slice(0, -".ip6.arpa".length).split(".");
    return labels.length === 32 && labels.every((label) => /^[0-9a-f]$/.test(label));
  }
  return false;
}

/** Why a query name is not acceptable for this query type, or undefined when it is. */
export function dnsQueryProblem(target: string, queryType: DNSQueryType): string | undefined {
  const value = target.trim();
  if (!value || value.length > 2048) return "must contain 1 to 2048 characters";
  if (queryType === "ptr") {
    if (isValidIP(value)) return undefined;
    const name = value.toLowerCase().replace(/\.$/, "");
    if (!validHostname(name) || !isReverseName(name)) {
      return "must be an IP address or a reverse (.in-addr.arpa or .ip6.arpa) name";
    }
    return undefined;
  }
  if (!validHostname(value.toLowerCase().replace(/\.$/, ""))) return "must be a valid hostname";
  return undefined;
}

export function validateDNSQueries(targets: string[], queryType: DNSQueryType): void {
  for (const target of targets) {
    const problem = dnsQueryProblem(target, queryType);
    if (problem) throw new Error(`Invalid DNS name “${target}”: ${problem}`);
  }
}

export function validateDNSResolvers(resolvers: DNSResolverInput[], transport: DNSTransport): void {
  for (const resolver of resolvers) {
    const problem = dnsResolverProblem(resolver, transport);
    if (problem) throw new Error(`Invalid DNS resolver “${resolver.address}”: ${problem}`);
  }
}

/**
 * The identity the Hub plans with: the address exactly as written, because a DoH
 * path is case-sensitive, plus the server name normalized like a hostname.
 */
function resolverKeyParts(resolver: DNSResolverInput): [string, string] {
  const serverName = resolver.serverName?.trim().replace(/\.$/, "").toLowerCase() ?? "";
  return [resolver.address.trim(), serverName];
}

/** A JSON tuple, so no separator inside an address or a name can alias another pair. */
function resolverKey(resolver: DNSResolverInput): string {
  return JSON.stringify(resolverKeyParts(resolver));
}

/** Resolver entries in input order, without exact duplicates. */
export function splitDNSResolvers(value: string): DNSResolverInput[] {
  const seen = new Set<string>();
  const resolvers: DNSResolverInput[] = [];
  for (const entry of value.split(/[\n,]+/).map((item) => item.trim()).filter(Boolean)) {
    const [address, ...rest] = entry.split(/\s+/);
    const resolver: DNSResolverInput = rest.length > 0 ? { address, serverName: rest.join(" ") } : { address };
    const key = resolverKey(resolver);
    if (seen.has(key)) continue;
    seen.add(key);
    resolvers.push(resolver);
  }
  return resolvers;
}

/** How many planned targets the Hub derives from these queries and resolvers. */
export function dnsExpandedTargetCount(queries: string[], resolvers: DNSResolverInput[]): number {
  const pairs = new Set<string>();
  for (const query of queries) {
    // A query name is canonical lower case; a resolver address is compared as written.
    const name = query.trim().toLowerCase().replace(/\.$/, "");
    for (const resolver of resolvers) {
      pairs.add(JSON.stringify([name, ...resolverKeyParts(resolver)]));
    }
  }
  return pairs.size;
}

function createDNSTaskRequest(draft: ProbeTaskDraft, sources: string[], targets: string[]): CreateTaskRequest {
  const resolvers = splitDNSResolvers(draft.dnsResolvers);
  if (resolvers.length === 0) throw new Error("Enter at least one resolver");
  validateDNSQueries(targets, draft.dnsQueryType);
  validateDNSResolvers(resolvers, draft.dnsTransport);
  // The Hub expands every query against every resolver before it counts cells.
  const expanded = dnsExpandedTargetCount(targets, resolvers);
  if (sources.length * expanded > MAX_TASK_CELLS) {
    throw new Error(`A task cannot exceed ${MAX_TASK_CELLS} source/target cells`);
  }
  // DNS never inherits continuous probes, L4 packet types, TTL ranges or IP preferences.
  const count = bounded(integer(draft.count, "Count", 1), "Count", 1, 1000);
  const spec: TaskSpec = {
    sources: sources.map((node_name) => ({ node_name })),
    targets: targets.map((input) => ({ kind: "dns", input })),
    dns: {
      resolvers: resolvers.map((resolver) => {
        const address = resolver.address.trim();
        const serverName = resolver.serverName?.trim();
        return serverName ? { address, server_name: serverName } : { address };
      }),
      query_type: draft.dnsQueryType,
      transport: draft.dnsTransport,
    },
    count,
    interval_ms: bounded(integer(draft.intervalMS, "Interval", 1000), "Interval", 1, 3_600_000),
    pkt_timeout_ms: bounded(integer(draft.packetTimeoutMS, "Packet timeout", 3000), "Packet timeout", 10, 10_000),
  };
  return { kind: "dns", spec, client: { name: "web" } };
}

export function createTaskRequest(draft: ProbeTaskDraft): CreateTaskRequest {
  const sources = Array.from(new Set(draft.sources.map((source) => source.trim()).filter(Boolean)));
  const targets = splitTargets(draft.targetsInput);
  if (sources.length === 0) throw new Error("Select at least one source");
  if (targets.length === 0) throw new Error("Enter at least one target");
  if (draft.kind === "dns") return createDNSTaskRequest(draft, sources, targets);
  if (draft.kind === "traceroute" && targets.length !== 1) {
    throw new Error("Traceroute requires exactly one target");
  }
  if (draft.kind === "traceroute" && draft.l4PacketType === "tcp") {
    throw new Error("Traceroute supports ICMP or UDP, not TCP");
  }
  validateProbeTargets(targets, draft.kind, draft.l4PacketType);
  if (sources.length * targets.length > MAX_TASK_CELLS) {
    throw new Error(`A task cannot exceed ${MAX_TASK_CELLS} source/target cells`);
  }

  const count = integer(draft.count, "Count", 1);
  if (count !== -1) bounded(count, "Count", 1, 1000);
  const spec: TaskSpec = {
    sources: sources.map((node_name) => ({ node_name })),
    targets: targets.map((input) => ({ kind: "host", input })),
    l4_packet_type: draft.l4PacketType,
    count,
    interval_ms: bounded(integer(draft.intervalMS, "Interval", 1000), "Interval", 1, 3_600_000),
    pkt_timeout_ms: bounded(integer(draft.packetTimeoutMS, "Packet timeout", 3000), "Packet timeout", 1, 600_000),
  };
  if (draft.ipPreference === "v4") spec.prefer_v4 = true;
  if (draft.ipPreference === "v6") spec.prefer_v6 = true;
  if (draft.kind === "traceroute") {
    spec.first_ttl = bounded(integer(draft.firstTTL, "First TTL", 1), "First TTL", 1, 255);
    spec.max_hops = bounded(integer(draft.maxHops, "Maximum hops", 30), "Maximum hops", spec.first_ttl, 255);
  }
  return { kind: draft.kind, spec, client: { name: "web" } };
}
