import { isValid as isValidIP, parse as parseIP } from "ipaddr.js";
import type { ProbeTaskKind, ProbeTransport, TaskSpec } from "./task-types";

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

export function createTaskRequest(draft: ProbeTaskDraft): CreateTaskRequest {
  const sources = Array.from(new Set(draft.sources.map((source) => source.trim()).filter(Boolean)));
  const targets = splitTargets(draft.targetsInput);
  if (sources.length === 0) throw new Error("Select at least one source");
  if (targets.length === 0) throw new Error("Enter at least one target");
  if (draft.kind === "traceroute" && targets.length !== 1) {
    throw new Error("Traceroute requires exactly one target");
  }
  if (draft.kind === "traceroute" && draft.l4PacketType === "tcp") {
    throw new Error("Traceroute supports ICMP or UDP, not TCP");
  }
  validateProbeTargets(targets, draft.kind, draft.l4PacketType);
  if (sources.length * targets.length > 256) throw new Error("A task cannot exceed 256 source/target cells");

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
