import { describe, expect, it } from "vitest";
import { aggregatePingEvents, aggregateTracerouteEvents } from "../task-results";
import type { ProbeReply } from "../task-types";
import { probeEvent, taskFixture } from "./fixtures";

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
