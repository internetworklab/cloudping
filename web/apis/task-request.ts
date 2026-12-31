import type { ProbeTaskKind, TaskSpec } from "./task-types";

export interface ProbeTaskDraft {
  kind: ProbeTaskKind;
  sources: string[];
  targetsInput: string;
  count: string;
  intervalMS: string;
  packetTimeoutMS: string;
  l4PacketType: "icmp" | "udp";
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

export function withProbeTransport(draft: ProbeTaskDraft, transport: "icmp" | "udp"): ProbeTaskDraft {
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

export function createTaskRequest(draft: ProbeTaskDraft): CreateTaskRequest {
  const sources = Array.from(new Set(draft.sources.map((source) => source.trim()).filter(Boolean)));
  const targets = splitTargets(draft.targetsInput);
  if (sources.length === 0) throw new Error("Select at least one source");
  if (targets.length === 0) throw new Error("Enter at least one target");
  if (draft.kind === "traceroute" && targets.length !== 1) {
    throw new Error("Traceroute requires exactly one target");
  }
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
