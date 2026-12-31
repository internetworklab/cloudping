import { describe, expect, it } from "vitest";
import { aggregateTracerouteEvents } from "../../apis/task-results";
import { probeEvent, taskFixture } from "../../apis/__tests__/fixtures";
import { buildTraceroute, tracerouteToText } from "../traceroute";

const task = taskFixture("traceroute");
const events = [
  probeEvent({ task, seq: 1, hop: 1, sourceIndex: 0, targetIndex: 0, sample: 1, rttNS: [1_000_000], replies: [{ peer: "192.0.2.1", rdns: "hop-1.test", last_hop: false }] }),
  probeEvent({ task, seq: 2, hop: 1, sourceIndex: 0, targetIndex: 0, sample: 2, status: "timeout" }),
  probeEvent({ task, seq: 3, hop: 2, sourceIndex: 0, targetIndex: 0, sample: 1, rttNS: [2_000_000], replies: [{ peer: "192.0.2.2", last_hop: true }] }),
  probeEvent({ task, seq: 4, hop: 2, sourceIndex: 0, targetIndex: 0, sample: 2, rttNS: [4_000_000], replies: [{ peer: "192.0.2.2", last_hop: true }] }),
];
const model = buildTraceroute(task, aggregateTracerouteEvents(task, events));

describe("buildTraceroute", () => {
  it("creates one path per source and target cell", () => {
    expect(model.paths).toHaveLength(4);
    const path = model.paths.find((item) => item.sourceName === "source-a" && item.target === "one.example");
    expect(path?.hops.map((hop) => hop.hop)).toEqual([1, 2]);
    expect(path?.reached).toBe(true);
    expect(path?.maxAvg).toBe(3);
  });

  it("aggregates replies, loss and latency per hop", () => {
    const path = model.paths.find((item) => item.sourceName === "source-a" && item.target === "one.example");
    expect(path?.hops[0]).toMatchObject({ sent: 2, received: 1, lossPercent: 50, min: 1, avg: 1, max: 1 });
    expect(path?.hops[0].peers).toEqual([
      expect.objectContaining({ peer: "192.0.2.1", rdns: "hop-1.test", rtts: [1], lastHop: false }),
    ]);
    expect(path?.hops[1]).toMatchObject({ sent: 2, received: 2, lossPercent: 0, min: 2, avg: 3, max: 4 });
  });

  it("keeps a path without events empty", () => {
    const path = model.paths.find((item) => item.sourceName === "source-b");
    expect(path?.hops).toEqual([]);
    expect(path?.reached).toBe(false);
  });
});

describe("tracerouteToText", () => {
  it("renders one section per path with hop lines", () => {
    const text = tracerouteToText(model);
    expect(text).toContain("source-a → one.example");
    expect(text).toContain(" 1  192.0.2.1 (hop-1.test)  1.0 ms");
    expect(text).toContain(" 2  192.0.2.2  3.0 ms");
    expect(text).toContain("source-b → 192.0.2.2");
  });
});

