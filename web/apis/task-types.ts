export type ProbeTaskKind = "ping" | "traceroute" | "dns";
export type ProbeTransport = "icmp" | "udp" | "tcp";

export type DNSQueryType = "a" | "aaaa" | "cname" | "mx" | "ns" | "ptr" | "txt";
export type DNSTransport = "udp" | "tcp" | "tls" | "http/2" | "http/3";

/** The Hub expands every query against every resolver into its own planned target. */
export interface DNSResolverSpec {
  address: string;
  server_name?: string;
}

export interface DNSSpec {
  resolvers: DNSResolverSpec[];
  query_type?: DNSQueryType;
  transport?: DNSTransport;
}

/** The planned, already expanded DNS identity of one target. */
export interface DNSTarget {
  resolver: string;
  query_type: string;
  transport: string;
  server_name?: string;
}

export type TaskStatus =
  | "pending"
  | "running"
  | "pausing"
  | "paused"
  | "cancelling"
  | "cancelled"
  | "completed"
  | "failed";

export interface SourceInfo {
  source_id: string;
  node_name: string;
  country_code?: string;
  city?: string;
  asn?: string;
  isp?: string;
  capabilities: string[];
  connected_at?: string;
  registered_at?: string;
  last_heartbeat?: string;
}

export interface SourceSpec { node_name: string }
export interface TargetSpec { kind: "host" | "dns"; input: string }

export interface TaskSpec {
  sources: SourceSpec[];
  targets: TargetSpec[];
  dns?: DNSSpec;
  l4_packet_type?: ProbeTransport;
  count?: number;
  interval_ms?: number;
  pkt_timeout_ms?: number;
  first_ttl?: number;
  max_hops?: number;
  prefer_v4?: boolean;
  prefer_v6?: boolean;
}

export interface TaskSource {
  source_id: string;
  node_name: string;
  agent_instance_id?: string;
}

export interface TaskTarget {
  target_id: string;
  kind: string;
  input: string;
  canonical_target_key: string;
  dns?: DNSTarget;
}

export interface TaskCell {
  cell_key: string;
  source_id: string;
  target_id: string;
}

export interface EffectiveSpec {
  l4_packet_type?: string;
  count: number;
  interval_ms: number;
  pkt_timeout_ms: number;
  first_ttl?: number;
  max_hops?: number;
}

export interface TaskError {
  code: string;
  message: string;
  source: string;
  attribution: string;
  confidence: string;
  stage: string;
  scope: string;
  terminal: boolean;
  retry_hint: string;
  details?: Record<string, unknown>;
  legacy_message?: string;
}

export interface Task {
  schema_version: "1.0";
  task_id: string;
  kind: ProbeTaskKind | string;
  spec: TaskSpec;
  plan: {
    sources: TaskSource[];
    targets: TaskTarget[];
    cells: TaskCell[];
    effective: EffectiveSpec;
  };
  desired_state: string;
  status: TaskStatus;
  status_reason?: TaskError;
  generation: number;
  revision: number;
  last_event_seq: number;
  last_event_at?: string;
  created_at: string;
  updated_at: string;
  started_at?: string;
  finished_at?: string;
  deleted_at?: string;
  deletion_state: string;
  client?: { name: string };
}

export interface ProbeReply {
  peer: string;
  rdns?: string;
  received_ttl?: number;
  size?: number;
  last_hop: boolean;
  received_at?: string;
  asn?: string;
  isp?: string;
  location?: string;
  region?: string;
  city?: string;
  country?: string;
  country_code?: string;
  latitude?: number;
  longitude?: number;
  inet_family?: number;
  icmp_type?: number;
  icmp_code?: number;
  ip_protocol?: number;
  set_mtu_to?: number;
  /** TCP Ping evidence (probe.tcp.result.v1); absent for ICMP and UDP replies. */
  peer_port?: number;
  mss?: number;
  tcp_header_len?: number;
  tcp_syn?: boolean;
  tcp_ack?: boolean;
  tcp_rst?: boolean;
}

export interface ProbePayload {
  protocol_seq: number;
  hop?: number;
  sent_ttl?: number;
  sent_at?: string;
  resolved_ip?: string;
  duplicate?: boolean;
  rtt_ns: number[];
  replies: ProbeReply[];
}

/** probe.dns.result.v1: one final result per query operation. */
export interface DNSResultPayload {
  resolver: string;
  query: string;
  query_type: string;
  transport: string;
  server_name?: string;
  rcode?: string;
  answers: string[];
  answers_truncated?: boolean;
  elapsed_ns: number;
  started_at: string;
}

export const DNS_RESULT_EVENT_TYPE = "probe.dns.result.v1";

export interface TaskEvent {
  schema_version: "1.0";
  event_id: string;
  task_id: string;
  stream_seq: number;
  generation: number;
  category: "probe" | "task" | "system";
  type: string;
  occurred_at?: string;
  received_at: string;
  persisted_at: string;
  agent_event_id?: string;
  source?: TaskSource;
  target?: TaskTarget;
  cell?: { cell_key: string; sample_seq: number };
  operation?: {
    operation_id: string;
    observation_seq: number;
    final: boolean;
  };
  outcome?: { status: string; rtt_ms?: number };
  matrix_eligible?: boolean;
  payload: unknown;
  error?: TaskError;
  warnings: TaskError[];
}

export interface StateChangePayload {
  from_state: TaskStatus;
  to_state: TaskStatus;
  reason?: TaskError;
  revision: number;
}

export type StreamMessageType =
  | "stream.ready.v1"
  | "event.v1"
  | "stream.heartbeat.v1"
  | "stream.error.v1"
  | "stream.end.v1";

export interface StreamMessage {
  protocol_version: string;
  message_type: StreamMessageType | string;
  task_id: string;
  subscription_id: string;
  event?: TaskEvent;
  requested_after_stream_seq?: number;
  next_stream_seq?: number;
  latest_stream_seq?: number;
  history_complete?: boolean;
  keyframe_url?: string;
  server_time?: string;
  code?: string;
  message?: string;
  resume_from_stream_seq?: number;
}

export function isTerminalTaskStatus(status: TaskStatus): boolean {
  return status === "completed" || status === "failed" || status === "cancelled";
}

export function stateChangeFromEvent(event: TaskEvent): StateChangePayload | undefined {
  if (event.category !== "task" || event.type !== "task.state_changed.v1") return undefined;
  if (!event.payload || typeof event.payload !== "object") return undefined;
  const payload = event.payload as Partial<StateChangePayload>;
  return typeof payload.to_state === "string" ? payload as StateChangePayload : undefined;
}
