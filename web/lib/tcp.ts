import type { ProbeReply } from "../apis/task-types";

// Presentation helpers for probe.tcp.result.v1 replies. Pure functions, no React.

/** True when a reply carries TCP Ping evidence; ICMP and UDP replies do not. */
export function isTCPReply(reply: ProbeReply): boolean {
  return (
    reply.ip_protocol === 6 ||
    reply.peer_port !== undefined ||
    reply.mss !== undefined ||
    reply.tcp_header_len !== undefined ||
    reply.tcp_syn !== undefined ||
    reply.tcp_ack !== undefined ||
    reply.tcp_rst !== undefined
  );
}

/** host:port, with IPv6 literals bracketed. Returns the peer alone without a usable port. */
export function formatEndpoint(peer: string, port?: number): string {
  if (typeof port !== "number" || !Number.isInteger(port) || port < 1 || port > 65_535) return peer;
  const host = peer.includes(":") && !peer.startsWith("[") ? `[${peer}]` : peer;
  return `${host}:${port}`;
}

/** Reported TCP flags in wire order, for example "SYN+ACK"; empty when none were reported. */
export function tcpFlags(reply: ProbeReply): string {
  const flags = [reply.tcp_syn && "SYN", reply.tcp_ack && "ACK", reply.tcp_rst && "RST"].filter(Boolean);
  return flags.join("+");
}

/** Compact facts for a TCP reply: flags, MSS and TCP header length. */
export function tcpFacts(reply: ProbeReply): string[] {
  const facts: string[] = [];
  const flags = tcpFlags(reply);
  if (flags) facts.push(flags);
  if (typeof reply.mss === "number") facts.push(`MSS ${reply.mss}`);
  if (typeof reply.tcp_header_len === "number") facts.push(`TCP header ${reply.tcp_header_len} B`);
  return facts;
}
