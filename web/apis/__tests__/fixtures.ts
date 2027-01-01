import type { ProbePayload, ProbeReply, ProbeTaskKind, Task, TaskError, TaskEvent } from "../task-types";

export function taskFixture(kind: ProbeTaskKind = "ping"): Task {
  const sources = [
    { source_id: "source-a", node_name: "source-a" },
    { source_id: "source-b", node_name: "source-b" },
  ];
  const targets = [
    { target_id: "T000001", kind: "host", input: "one.example", canonical_target_key: "host:name:one.example" },
    { target_id: "T000002", kind: "host", input: "192.0.2.2", canonical_target_key: "host:ip:192.0.2.2" },
  ];
  return {
    schema_version: "1.0", task_id: "task-1", kind,
    spec: { sources: sources.map((node_name) => ({ node_name: node_name.node_name })), targets: targets.map((target) => ({ kind: "host", input: target.input })) },
    plan: {
      sources, targets,
      cells: sources.flatMap((source) => targets.map((target) => ({
        cell_key: `${source.source_id}/${target.target_id}`, source_id: source.source_id, target_id: target.target_id,
      }))),
      effective: { count: 4, interval_ms: 1000, pkt_timeout_ms: 3000, l4_packet_type: "icmp" },
    },
    desired_state: "running", status: "running", generation: 1, revision: 1, last_event_seq: 0,
    created_at: "2026-01-01T00:00:00Z", updated_at: "2026-01-01T00:00:00Z", deletion_state: "active",
  };
}

/** A Ping Task planned for TCP: kind stays ping and only the transport changes. */
export function tcpTaskFixture(): Task {
  const task = taskFixture("ping");
  const targets = [
    { target_id: "T000001", kind: "host", input: "one.example:443", canonical_target_key: "host:name:one.example:443" },
    { target_id: "T000002", kind: "host", input: "[2001:db8::2]:8443", canonical_target_key: "host:ip:[2001:db8::2]:8443" },
  ];
  return {
    ...task,
    spec: { ...task.spec, l4_packet_type: "tcp", targets: targets.map((target) => ({ kind: "host", input: target.input })) },
    plan: { ...task.plan, targets, effective: { ...task.plan.effective, l4_packet_type: "tcp" } },
  };
}

/** A SYN-ACK reply as emitted by probe.tcp.result.v1. */
export function tcpReply(overrides: Partial<ProbeReply> = {}): ProbeReply {
  return {
    peer: "192.0.2.1", last_hop: true, received_ttl: 52, size: 60, inet_family: 4, ip_protocol: 6,
    peer_port: 443, mss: 1460, tcp_header_len: 24, tcp_syn: true, tcp_ack: true,
    ...overrides,
  };
}

export function probeEvent(options: {
  task?: Task;
  seq: number;
  sourceIndex?: number;
  targetIndex?: number;
  sample: number;
  observation?: number;
  final?: boolean;
  status?: string;
  replies?: ProbeReply[];
  rttNS?: number[];
  hop?: number;
  resolvedIP?: string;
  duplicate?: boolean;
  type?: string;
  protocolSeq?: number;
  outcomeRTTMS?: number;
  error?: TaskError;
  matrixEligible?: boolean;
}): TaskEvent {
  const task = options.task ?? taskFixture(options.hop ? "traceroute" : "ping");
  const source = task.plan.sources[options.sourceIndex ?? 0];
  const target = task.plan.targets[options.targetIndex ?? 0];
  const payload: ProbePayload = {
    protocol_seq: options.protocolSeq ?? options.sample,
    hop: options.hop,
    resolved_ip: options.resolvedIP,
    duplicate: options.duplicate,
    rtt_ns: options.rttNS ?? [],
    replies: options.replies ?? [],
  };
  return {
    schema_version: "1.0", event_id: `${task.task_id}:${options.seq}`, task_id: task.task_id,
    stream_seq: options.seq, generation: 1, category: "probe",
    type: options.type ?? (options.hop ? "probe.traceroute.hop.v1" : "probe.icmp.result.v1"),
    received_at: "2026-01-01T00:00:00Z", persisted_at: "2026-01-01T00:00:00Z",
    source, target,
    cell: { cell_key: `${source.source_id}/${target.target_id}`, sample_seq: options.sample },
    operation: { operation_id: `${source.source_id}/${target.target_id}/${options.sample}`, observation_seq: options.observation ?? 0, final: options.final ?? true },
    outcome: { status: options.status ?? "ok", rtt_ms: options.outcomeRTTMS },
    matrix_eligible: options.matrixEligible,
    payload,
    error: options.error,
    warnings: [],
  };
}

export function streamMessage(taskID: string, sequence: number, event?: TaskEvent) {
  return {
    protocol_version: "1.0", message_type: event ? "event.v1" : "stream.ready.v1",
    task_id: taskID, subscription_id: `sub-${sequence}`, event,
    requested_after_stream_seq: sequence, next_stream_seq: sequence + 1,
    latest_stream_seq: sequence, history_complete: true, keyframe_url: `/api/v1/tasks/${taskID}/keyframe?as_of_stream_seq=${sequence}`,
  };
}
