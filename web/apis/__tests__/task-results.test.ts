import { describe, expect, it } from "vitest";
import { aggregatePingEvents, aggregateTracerouteEvents } from "../task-results";
import type { ProbeReply, TaskError } from "../task-types";
import { probeEvent, taskFixture, tcpReply, tcpTaskFixture } from "./fixtures";

const firstPeer: ProbeReply = {
  peer: "192.0.2.1", rdns: "first.example", last_hop: true, received_ttl: 52, size: 64,
  asn: "AS64500", isp: "Example Net", city: "Test City", country_code: "TC",
};
const secondPeer: ProbeReply = {
  peer: "198.51.100.1", rdns: "second.example", last_hop: false, asn: "AS64501", location: "Other Location",
};

describe("Ping aggregation", () => {
  it("retains every source, target, sample and reply with RTT and enrichment", () => {
    const task = taskFixture("ping");
    const result = aggregatePingEvents(task, [
      probeEvent({ task, seq: 1, sample: 1, replies: [firstPeer, secondPeer], rttNS: [1_500_000, 2_500_000], resolvedIP: "192.0.2.1" }),
      probeEvent({ task, seq: 2, sample: 2, status: "timeout" }),
      probeEvent({ task, seq: 3, sourceIndex: 1, targetIndex: 1, sample: 1, replies: [secondPeer], rttNS: [3_000_000], observation: 1 }),
    ]);
    expect(result.cells).toHaveLength(4);
    const first = result.cells[0];
    expect(first.samples).toHaveLength(2);
    expect(first.samples[0].replies).toHaveLength(2);
    expect(first.samples[0].replies.map((reply) => reply.rttMS)).toEqual([1.5, 2.5]);
    expect(first.samples[0].replies[0]).toMatchObject({ asn: "AS64500", city: "Test City", resolvedIP: "192.0.2.1" });
    expect(first.samples[1].outcomes[0].status).toBe("timeout");
    expect(first.receivedSamples).toBe(1);
    expect(first.lossPercent).toBe(50);
    expect(first.minRTT).toBe(1.5);
    expect(first.maxRTT).toBe(2.5);
    const otherCell = result.cells.find((cell) => cell.cellKey === "source-b/T000002");
    expect(otherCell?.samples[0].replies[0].peer).toBe("198.51.100.1");
  });

  it("keeps incremental observations and reports reply/RTT cardinality problems", () => {
    const task = taskFixture();
    const result = aggregatePingEvents(task, [
      probeEvent({ task, seq: 1, sample: 1, observation: 0, final: false, replies: [firstPeer], rttNS: [1_000_000] }),
      probeEvent({ task, seq: 2, sample: 1, observation: 1, replies: [secondPeer], rttNS: [], duplicate: true }),
    ]);
    expect(result.cells[0].samples[0].replies.map((reply) => reply.observationSeq)).toEqual([0, 1]);
    expect(result.cells[0].samples[0].replies[1].duplicate).toBe(true);
    expect(result.issues[0]).toContain("1 replies but 0 RTT");
  });
});

describe("Traceroute aggregation", () => {
  it("retains multiple rounds, hops and ECMP peers", () => {
    const task = taskFixture("traceroute");
    const result = aggregateTracerouteEvents(task, [
      probeEvent({ task, seq: 1, sample: 2, hop: 2, replies: [secondPeer], rttNS: [4_000_000] }),
      probeEvent({ task, seq: 2, sample: 1, hop: 1, replies: [firstPeer, secondPeer], rttNS: [1_000_000, 2_000_000] }),
      probeEvent({ task, seq: 3, sample: 1, hop: 2, status: "timeout" }),
      probeEvent({ task, seq: 4, sample: 2, hop: 1, replies: [secondPeer], rttNS: [3_000_000] }),
    ]);
    const hops = result.cells[0].hops;
    expect(hops.map((hop) => hop.hop)).toEqual([1, 2]);
    expect(hops[0].samples.map((sample) => sample.sampleSeq)).toEqual([1, 2]);
    expect(hops[0].samples[0].replies.map((reply) => reply.peer)).toEqual(["192.0.2.1", "198.51.100.1"]);
    expect(hops[1].samples[0].outcomes[0].status).toBe("timeout");
    expect(hops[1].samples[1].replies[0].rttMS).toBe(4);
  });

  it("requires an explicit valid hop rather than dropping malformed events", () => {
    const task = taskFixture("traceroute");
    const result = aggregateTracerouteEvents(task, [probeEvent({ task, seq: 1, sample: 1, replies: [firstPeer], rttNS: [1_000_000] })]);
    expect(result.cells[0].hops).toEqual([]);
    expect(result.issues[0]).toContain("positive hop");
  });
});

describe("TCP Ping aggregation", () => {
  const task = tcpTaskFixture();
  const timeoutError: TaskError = {
    code: "reply_timeout", message: "no reply was observed before the probe deadline",
    source: "agent", attribution: "unknown", confidence: "unattributed", stage: "receive",
    scope: "observation", terminal: true, retry_hint: "unknown",
  };

  it("keeps TCP evidence, 1-based protocol sequences and RTT from payload and outcome", () => {
    const result = aggregatePingEvents(task, [
      probeEvent({
        task, seq: 1, sample: 1, type: "probe.tcp.result.v1", protocolSeq: 1, matrixEligible: true,
        replies: [tcpReply()], rttNS: [12_500_000], outcomeRTTMS: 12.5, resolvedIP: "192.0.2.1",
      }),
      probeEvent({ task, seq: 2, sample: 2, type: "probe.tcp.result.v1", protocolSeq: 2, status: "timeout", error: timeoutError }),
      probeEvent({
        task, seq: 3, sample: 3, targetIndex: 1, type: "probe.tcp.result.v1", protocolSeq: 3,
        replies: [tcpReply({ peer: "2001:db8::2", peer_port: 8443, mss: 1440, tcp_header_len: 32, inet_family: 6 })],
        rttNS: [40_000_000], outcomeRTTMS: 40,
      }),
    ]);
    expect(result.issues).toEqual([]);
    const first = result.cells[0];
    expect(first.samples.map((sample) => sample.sampleSeq)).toEqual([1, 2]);
    expect(first.samples[0].replies[0]).toMatchObject({
      peer: "192.0.2.1", peer_port: 443, mss: 1460, tcp_header_len: 24, tcp_syn: true, tcp_ack: true,
      ip_protocol: 6, rttMS: 12.5, protocolSeq: 1, outcome: "ok", resolvedIP: "192.0.2.1",
    });
    expect(first.samples[0].outcomes[0]).toMatchObject({ status: "ok", rttMS: 12.5 });
    expect(first.samples[1].replies).toEqual([]);
    expect(first.samples[1].outcomes[0]).toMatchObject({ status: "timeout", error: { code: "reply_timeout" } });
    expect(first.receivedSamples).toBe(1);
    expect(first.lossPercent).toBe(50);
    expect(first.minRTT).toBe(12.5);
    expect(first.avgRTT).toBe(12.5);
    expect(first.maxRTT).toBe(12.5);
    const second = result.cells.find((cell) => cell.cellKey === "source-a/T000002");
    expect(second?.samples[0].replies[0]).toMatchObject({
      peer: "2001:db8::2", peer_port: 8443, mss: 1440, tcp_header_len: 32, protocolSeq: 3, rttMS: 40,
    });
  });

  it("falls back to outcome.rtt_ms only for a single-reply event", () => {
    const result = aggregatePingEvents(task, [
      probeEvent({ task, seq: 1, sample: 1, type: "probe.tcp.result.v1", replies: [tcpReply()], rttNS: [], outcomeRTTMS: 7.25 }),
      probeEvent({
        task, seq: 2, sample: 2, type: "probe.tcp.result.v1",
        replies: [tcpReply(), tcpReply({ peer: "192.0.2.9" })], rttNS: [], outcomeRTTMS: 9,
      }),
    ]);
    expect(result.cells[0].samples[0].replies[0].rttMS).toBe(7.25);
    expect(result.cells[0].samples[1].replies.map((reply) => reply.rttMS)).toEqual([undefined, undefined]);
    expect(result.issues).toHaveLength(2);
    expect(result.cells[0].minRTT).toBe(7.25);
  });

  it("keeps cell errors as error outcomes without replies", () => {
    const result = aggregatePingEvents(task, [
      probeEvent({
        task, seq: 1, sample: 1, type: "probe.tcp.result.v1", status: "error",
        error: { ...timeoutError, code: "agent_unavailable", message: "the source agent is unavailable or lacks the required ping protocol capability" },
      }),
    ]);
    expect(result.cells[0].samples[0].replies).toEqual([]);
    expect(result.cells[0].samples[0].outcomes[0]).toMatchObject({ status: "error", error: { code: "agent_unavailable" } });
    expect(result.cells[0].receivedSamples).toBe(0);
    expect(result.cells[0].minRTT).toBeUndefined();
  });
});
