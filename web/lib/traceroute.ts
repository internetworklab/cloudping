import type { TracerouteResults } from "../apis/task-results";
import type { Task } from "../apis/task-types";

// Hop model for a Traceroute Task: one path per source, one entry per hop.

export interface HopPeer {
  peer: string;
  rdns?: string;
  asn?: string;
  isp?: string;
  location?: string;
  countryCode?: string;
  rtts: number[];
  lastHop: boolean;
}

export interface TraceHop {
  hop: number;
  peers: HopPeer[];
  sent: number;
  received: number;
  lossPercent: number;
  min?: number;
  avg?: number;
  max?: number;
}

export interface TracePath {
  key: string;
  sourceId: string;
  sourceName: string;
  targetId: string;
  target: string;
  hops: TraceHop[];
  reached: boolean;
  /** Highest hop average, used to scale the latency bars. */
  maxAvg: number;
}

export interface TracerouteModel { paths: TracePath[]; issues: string[] }

export function buildTraceroute(_task: Task, results: TracerouteResults): TracerouteModel {
  const paths = results.cells.map((cell) => {
    const hops: TraceHop[] = cell.hops.map((hop) => {
      const peers = new Map<string, HopPeer>();
      let received = 0;
      for (const sample of hop.samples) {
        if (sample.replies.length > 0) received += 1;
        for (const reply of sample.replies) {
          const key = `${reply.peer}|${reply.rdns ?? ""}`;
          let entry = peers.get(key);
          if (!entry) {
            entry = {
              peer: reply.peer,
              rdns: reply.rdns,
              asn: reply.asn,
              isp: reply.isp,
              location: reply.location ?? ([reply.city, reply.region, reply.country].filter(Boolean).join(", ") || undefined),
              countryCode: reply.country_code,
              rtts: [],
              lastHop: false,
            };
            peers.set(key, entry);
          }
          if (typeof reply.rttMS === "number" && Number.isFinite(reply.rttMS)) entry.rtts.push(reply.rttMS);
          entry.lastHop ||= reply.last_hop === true;
        }
      }
      const sent = hop.samples.length;
      const rtts = Array.from(peers.values()).flatMap((peer) => peer.rtts);
      return {
        hop: hop.hop,
        peers: Array.from(peers.values()),
        sent,
        received,
        lossPercent: sent ? ((sent - received) * 100) / sent : 0,
        min: rtts.length ? Math.min(...rtts) : undefined,
        avg: rtts.length ? rtts.reduce((sum, rtt) => sum + rtt, 0) / rtts.length : undefined,
        max: rtts.length ? Math.max(...rtts) : undefined,
      };
    });
    return {
      key: cell.cellKey,
      sourceId: cell.source.source_id,
      sourceName: cell.source.node_name,
      targetId: cell.target.target_id,
      target: cell.target.input,
      hops,
      reached: hops.some((hop) => hop.peers.some((peer) => peer.lastHop)),
      maxAvg: hops.reduce((max, hop) => (hop.avg !== undefined && hop.avg > max ? hop.avg : max), 0),
    };
  });
  return { paths, issues: results.issues };
}

export function tracerouteToText(model: TracerouteModel): string {
  const lines: string[] = [];
  for (const path of model.paths) {
    lines.push(`${path.sourceName} → ${path.target}`);
    for (const hop of path.hops) {
      const peers = hop.peers.length
        ? hop.peers.map((peer) => (peer.rdns ? `${peer.peer} (${peer.rdns})` : peer.peer)).join(", ")
        : "*";
      const rtt = hop.avg === undefined ? "no reply" : `${hop.avg.toFixed(1)} ms`;
      lines.push(`${String(hop.hop).padStart(2, " ")}  ${peers}  ${rtt}`);
    }
    lines.push("");
  }
  return lines.join("\n").trimEnd();
}
