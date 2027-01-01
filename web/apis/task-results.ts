import type { ProbePayload, ProbeReply, Task, TaskError, TaskEvent, TaskSource, TaskTarget } from "./task-types";

export interface ReplyObservation extends ProbeReply {
  sampleSeq: number;
  observationSeq: number;
  streamSeq: number;
  rttMS?: number;
  outcome: string;
  protocolSeq: number;
  resolvedIP?: string;
  duplicate: boolean;
  final: boolean;
  error?: TaskError;
}

export interface OutcomeObservation {
  streamSeq: number;
  observationSeq: number;
  status: string;
  rttMS?: number;
  final: boolean;
  error?: TaskError;
}

export interface PingSampleResult {
  sampleSeq: number;
  replies: ReplyObservation[];
  outcomes: OutcomeObservation[];
  resolvedIPs: string[];
  final: boolean;
}

export interface PingCellResult {
  cellKey: string;
  source: TaskSource;
  target: TaskTarget;
  samples: PingSampleResult[];
  receivedSamples: number;
  lossPercent: number;
  minRTT?: number;
  avgRTT?: number;
  maxRTT?: number;
}

export interface PingResults { cells: PingCellResult[]; issues: string[] }

export interface TracerouteSampleResult {
  sampleSeq: number;
  replies: ReplyObservation[];
  outcomes: OutcomeObservation[];
  final: boolean;
}

export interface TracerouteHopResult {
  hop: number;
  samples: TracerouteSampleResult[];
}

export interface TracerouteCellResult {
  cellKey: string;
  source: TaskSource;
  target: TaskTarget;
  hops: TracerouteHopResult[];
}

export interface TracerouteResults { cells: TracerouteCellResult[]; issues: string[] }

function parsePayload(event: TaskEvent): ProbePayload {
  if (!event.payload || typeof event.payload !== "object") {
    throw new Error("payload is not an object");
  }
  const payload = event.payload as Partial<ProbePayload>;
  if (typeof payload.protocol_seq !== "number" || !Array.isArray(payload.rtt_ns) || !Array.isArray(payload.replies)) {
    throw new Error("protocol_seq, rtt_ns and replies are required");
  }
  return payload as ProbePayload;
}

function endpoints(event: TaskEvent): { cellKey: string; source: TaskSource; target: TaskTarget } {
  if (!event.source || !event.target || !event.cell) throw new Error("source, target and cell are required");
  return { cellKey: event.cell.cell_key, source: event.source, target: event.target };
}

function finite(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined;
}

/** Per-reply RTT in milliseconds: payload.rtt_ns first, then outcome.rtt_ms. */
function replyRTT(event: TaskEvent, payload: ProbePayload, index: number): number | undefined {
  const nanoseconds = finite(payload.rtt_ns[index]);
  if (nanoseconds !== undefined) return nanoseconds / 1e6;
  // TCP results repeat the RTT on the outcome; it describes a single-reply event.
  if (payload.replies.length === 1 && index === 0) return finite(event.outcome?.rtt_ms);
  return undefined;
}

function observations(event: TaskEvent, payload: ProbePayload): ReplyObservation[] {
  const sampleSeq = event.cell!.sample_seq;
  const observationSeq = event.operation?.observation_seq ?? 0;
  const outcome = event.outcome?.status ?? "unknown";
  return payload.replies.map((reply, index) => ({
    ...reply,
    peer: reply.peer || "(unknown peer)",
    sampleSeq,
    observationSeq,
    streamSeq: event.stream_seq,
    rttMS: replyRTT(event, payload, index),
    outcome,
    protocolSeq: payload.protocol_seq,
    resolvedIP: payload.resolved_ip,
    duplicate: payload.duplicate === true,
    final: event.operation?.final === true,
    error: event.error,
  }));
}

function outcome(event: TaskEvent): OutcomeObservation {
  return {
    streamSeq: event.stream_seq,
    observationSeq: event.operation?.observation_seq ?? 0,
    status: event.outcome?.status ?? "unknown",
    rttMS: finite(event.outcome?.rtt_ms),
    final: event.operation?.final === true,
    error: event.error,
  };
}

function unknownSource(sourceID: string): TaskSource {
  return { source_id: sourceID, node_name: sourceID || "(unknown source)" };
}

function unknownTarget(targetID: string): TaskTarget {
  return { target_id: targetID || "(unknown target)", kind: "host", input: targetID || "(unknown target)", canonical_target_key: "" };
}

function plannedCells(task: Task) {
  return task.plan.cells.map((cell) => ({
    cell,
    source: task.plan.sources.find((source) => source.source_id === cell.source_id) ?? unknownSource(cell.source_id),
    target: task.plan.targets.find((target) => target.target_id === cell.target_id) ?? unknownTarget(cell.target_id),
  }));
}

export function aggregatePingEvents(task: Task, events: TaskEvent[]): PingResults {
  const cells = new Map<string, PingCellResult & { sampleMap: Map<number, PingSampleResult> }>();
  for (const { cell, source, target } of plannedCells(task)) {
    cells.set(cell.cell_key, {
      cellKey: cell.cell_key, source, target, samples: [], sampleMap: new Map(),
      receivedSamples: 0, lossPercent: 0,
    });
  }
  const issues: string[] = [];
  for (const event of events) {
    if (event.category !== "probe") continue;
    try {
      const { cellKey, source, target } = endpoints(event);
      const payload = parsePayload(event);
      let cell = cells.get(cellKey);
      if (!cell) {
        cell = { cellKey, source, target, samples: [], sampleMap: new Map(), receivedSamples: 0, lossPercent: 0 };
        cells.set(cellKey, cell);
      }
      const sampleSeq = event.cell!.sample_seq;
      let sample = cell.sampleMap.get(sampleSeq);
      if (!sample) {
        sample = { sampleSeq, replies: [], outcomes: [], resolvedIPs: [], final: false };
        cell.sampleMap.set(sampleSeq, sample);
      }
      sample.replies.push(...observations(event, payload));
      sample.outcomes.push(outcome(event));
      if (payload.resolved_ip && !sample.resolvedIPs.includes(payload.resolved_ip)) sample.resolvedIPs.push(payload.resolved_ip);
      sample.final ||= event.operation?.final === true;
      if (payload.replies.length !== payload.rtt_ns.length) {
        issues.push(`Event ${event.stream_seq}: ${payload.replies.length} replies but ${payload.rtt_ns.length} RTT values`);
      }
    } catch (error) {
      issues.push(`Event ${event.stream_seq}: ${error instanceof Error ? error.message : String(error)}`);
    }
  }
  const result = Array.from(cells.values()).map((cell) => {
    const samples = Array.from(cell.sampleMap.values()).sort((a, b) => a.sampleSeq - b.sampleSeq);
    const rtts = samples.flatMap((sample) => sample.replies.map((reply) => reply.rttMS)).filter((rtt): rtt is number => typeof rtt === "number" && Number.isFinite(rtt));
    const receivedSamples = samples.filter((sample) => sample.replies.length > 0).length;
    return {
      cellKey: cell.cellKey,
      source: cell.source,
      target: cell.target,
      samples,
      receivedSamples,
      lossPercent: samples.length ? (samples.length - receivedSamples) * 100 / samples.length : 0,
      minRTT: rtts.length ? Math.min(...rtts) : undefined,
      avgRTT: rtts.length ? rtts.reduce((sum, rtt) => sum + rtt, 0) / rtts.length : undefined,
      maxRTT: rtts.length ? Math.max(...rtts) : undefined,
    };
  });
  return { cells: result, issues };
}

export function aggregateTracerouteEvents(task: Task, events: TaskEvent[]): TracerouteResults {
  const cells = new Map<string, TracerouteCellResult & { hopMap: Map<number, TracerouteHopResult & { sampleMap: Map<number, TracerouteSampleResult> }> }>();
  for (const { cell, source, target } of plannedCells(task)) {
    cells.set(cell.cell_key, { cellKey: cell.cell_key, source, target, hops: [], hopMap: new Map() });
  }
  const issues: string[] = [];
  for (const event of events) {
    if (event.category !== "probe") continue;
    try {
      const { cellKey, source, target } = endpoints(event);
      const payload = parsePayload(event);
      if (!Number.isInteger(payload.hop) || (payload.hop ?? 0) < 1) throw new Error("a positive hop is required");
      let cell = cells.get(cellKey);
      if (!cell) {
        cell = { cellKey, source, target, hops: [], hopMap: new Map() };
        cells.set(cellKey, cell);
      }
      const hopNumber = payload.hop!;
      let hop = cell.hopMap.get(hopNumber);
      if (!hop) {
        hop = { hop: hopNumber, samples: [], sampleMap: new Map() };
        cell.hopMap.set(hopNumber, hop);
      }
      const sampleSeq = event.cell!.sample_seq;
      let sample = hop.sampleMap.get(sampleSeq);
      if (!sample) {
        sample = { sampleSeq, replies: [], outcomes: [], final: false };
        hop.sampleMap.set(sampleSeq, sample);
      }
      sample.replies.push(...observations(event, payload));
      sample.outcomes.push(outcome(event));
      sample.final ||= event.operation?.final === true;
      if (payload.replies.length !== payload.rtt_ns.length) {
        issues.push(`Event ${event.stream_seq}: ${payload.replies.length} replies but ${payload.rtt_ns.length} RTT values`);
      }
    } catch (error) {
      issues.push(`Event ${event.stream_seq}: ${error instanceof Error ? error.message : String(error)}`);
    }
  }
  return {
    cells: Array.from(cells.values()).map((cell) => ({
      cellKey: cell.cellKey,
      source: cell.source,
      target: cell.target,
      hops: Array.from(cell.hopMap.values()).sort((a, b) => a.hop - b.hop).map((hop) => ({
        hop: hop.hop,
        samples: Array.from(hop.sampleMap.values()).sort((a, b) => a.sampleSeq - b.sampleSeq),
      })),
    })),
    issues,
  };
}
