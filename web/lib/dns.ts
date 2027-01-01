import type { DNSSampleResult, DNSResults } from "../apis/task-results";
import type { Task, TaskError } from "../apis/task-types";
import { formatRTT } from "./format";

// View model for a DNS Task: one cell per source and expanded query/resolver
// pair, one sample per round. Pure functions, so the view stays declarative.

export type DNSStatusTone = "ok" | "neutral" | "warning" | "error";

export interface DNSSampleModel {
  sampleSeq: number;
  streamSeq: number;
  query: string;
  resolver: string;
  queryType: string;
  transport: string;
  serverName?: string;
  status: string;
  rcode?: string;
  answers: string[];
  answersTruncated: boolean;
  elapsedMS?: number;
  startedAt: string;
  error?: TaskError;
  final: boolean;
}

export interface DNSCellModel {
  key: string;
  sourceId: string;
  sourceName: string;
  targetId: string;
  query: string;
  resolver: string;
  queryType: string;
  transport: string;
  serverName?: string;
  samples: DNSSampleModel[];
  /** Samples received so far, and how many of them the resolver answered. */
  sent: number;
  replied: number;
  /** Samples the plan expects per cell. */
  expected: number;
  min?: number;
  avg?: number;
  max?: number;
  latest?: DNSSampleModel;
  /** Every distinct answer seen in this cell, in first-seen order. */
  answers: string[];
  answersTruncated: boolean;
}

export interface DNSModel { cells: DNSCellModel[]; issues: string[] }

export function dnsTransportLabel(transport: string): string {
  switch (transport) {
    case "udp": return "UDP";
    case "tcp": return "TCP";
    case "tls": return "DoT";
    case "http/2": return "DoH (HTTP/2)";
    case "http/3": return "DoH (HTTP/3)";
    default: return transport.toUpperCase();
  }
}

/** The RCODE when the resolver sent one, otherwise the outcome status. */
export function dnsStatusLabel(sample: { status: string; rcode?: string }): string {
  if (sample.rcode) return sample.rcode.toUpperCase();
  switch (sample.status) {
    case "ok": return "NOERROR";
    case "timeout": return "TIMEOUT";
    case "name_not_resolved": return "NOT RESOLVED";
    case "protocol_error": return "PROTOCOL ERROR";
    default: return sample.status.toUpperCase();
  }
}

/**
 * NXDOMAIN is an ordinary measurement result, and a timeout or SERVFAIL is a
 * structured status of that query. Only setup and transport failures read as errors.
 */
export function dnsStatusTone(sample: { status: string }): DNSStatusTone {
  switch (sample.status) {
    case "ok": return "ok";
    case "nxdomain": return "neutral";
    case "timeout":
    case "servfail":
    case "refused":
    case "protocol_error": return "warning";
    default: return "error";
  }
}

function toSample(sample: DNSSampleResult): DNSSampleModel | undefined {
  const result = sample.results[sample.results.length - 1];
  if (!result) return undefined;
  return {
    sampleSeq: sample.sampleSeq,
    streamSeq: result.streamSeq,
    query: result.query,
    resolver: result.resolver,
    queryType: result.queryType,
    transport: result.transport,
    serverName: result.serverName,
    status: result.status,
    rcode: result.rcode,
    answers: result.answers,
    answersTruncated: result.answersTruncated,
    elapsedMS: result.elapsedMS,
    startedAt: result.startedAt,
    error: result.error,
    final: sample.final,
  };
}

export function buildDNSModel(task: Task, results: DNSResults): DNSModel {
  const expected = task.plan.effective.count;
  const cells: DNSCellModel[] = results.cells.map((cell) => {
    const samples = cell.samples.map(toSample).filter((sample): sample is DNSSampleModel => sample !== undefined);
    const latest = samples[samples.length - 1];
    const answers: string[] = [];
    let answersTruncated = false;
    for (const sample of samples) {
      for (const answer of sample.answers) if (!answers.includes(answer)) answers.push(answer);
      answersTruncated ||= sample.answersTruncated;
    }
    return {
      key: cell.cellKey,
      sourceId: cell.source.source_id,
      sourceName: cell.source.node_name,
      targetId: cell.target.target_id,
      // The plan names every cell up front; a result only fills in what is missing.
      query: cell.target.input || latest?.query || "",
      resolver: cell.dns?.resolver ?? latest?.resolver ?? "",
      queryType: cell.dns?.query_type ?? latest?.queryType ?? "",
      transport: cell.dns?.transport ?? latest?.transport ?? "",
      serverName: cell.dns?.server_name ?? latest?.serverName,
      samples,
      sent: samples.length,
      replied: cell.repliedSamples,
      expected,
      min: cell.minElapsedMS,
      avg: cell.avgElapsedMS,
      max: cell.maxElapsedMS,
      latest,
      answers,
      answersTruncated,
    };
  });
  return { cells, issues: results.issues };
}

/** Plain text of every cell and round, for pasting into tickets and chats. */
export function dnsToText(model: DNSModel): string {
  const lines: string[] = [];
  for (const cell of model.cells) {
    const serverName = cell.serverName ? ` (server name ${cell.serverName})` : "";
    const type = cell.queryType ? cell.queryType.toUpperCase() : "?";
    const transport = cell.transport ? dnsTransportLabel(cell.transport) : "?";
    lines.push(`${cell.sourceName} → ${cell.query} @ ${cell.resolver} · ${type} over ${transport}${serverName}`);
    if (cell.samples.length === 0) {
      lines.push("  no result yet");
      lines.push("");
      continue;
    }
    for (const sample of cell.samples) {
      const elapsed = sample.elapsedMS === undefined ? "—" : `${formatRTT(sample.elapsedMS)} ms`;
      const answers = sample.answers.length ? sample.answers.join(", ") : "no answers";
      const truncated = sample.answersTruncated ? " (truncated)" : "";
      const error = sample.error ? ` · ${sample.error.code}: ${sample.error.message}` : "";
      lines.push(`  #${sample.sampleSeq}  ${dnsStatusLabel(sample)}  ${elapsed}  ${answers}${truncated}${error}`);
    }
    lines.push("");
  }
  return lines.join("\n").trimEnd();
}
