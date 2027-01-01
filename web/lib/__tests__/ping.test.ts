import { describe, expect, it } from "vitest";
import { aggregatePingEvents } from "../../apis/task-results";
import { probeEvent, taskFixture, tcpReply, tcpTaskFixture } from "../../apis/__tests__/fixtures";
import { buildPingMatrix, cellKey, matrixToText, sortRows } from "../ping";

const task = taskFixture("ping");
const reply = (peer: string) => ({ peer, last_hop: true });

// source-a -> one.example: 10 ms then a timeout; source-a -> 192.0.2.2: 30 ms;
// source-b -> one.example: 20 ms; source-b -> 192.0.2.2: no events yet.
const events = [
  probeEvent({ task, seq: 1, sourceIndex: 0, targetIndex: 0, sample: 1, rttNS: [10_000_000], replies: [reply("192.0.2.1")] }),
  probeEvent({ task, seq: 2, sourceIndex: 0, targetIndex: 0, sample: 2, status: "timeout" }),
  probeEvent({ task, seq: 3, sourceIndex: 0, targetIndex: 1, sample: 1, rttNS: [30_000_000], replies: [reply("192.0.2.2")] }),
  probeEvent({ task, seq: 4, sourceIndex: 1, targetIndex: 0, sample: 1, rttNS: [20_000_000], replies: [reply("192.0.2.1")] }),
];
const results = aggregatePingEvents(task, events);

describe("buildPingMatrix", () => {
  it("lays out targets as rows and sources as columns", () => {
    const matrix = buildPingMatrix(task, results, "targets-rows");
    expect(matrix.rows.map((row) => row.label)).toEqual(["one.example", "192.0.2.2"]);
    expect(matrix.cols.map((col) => col.label)).toEqual(["source-a", "source-b"]);
    expect(matrix.cells.size).toBe(4);
    expect(matrix.expectedSamples).toBe(4);
  });

  it("aggregates samples, loss and latency per cell", () => {
    const matrix = buildPingMatrix(task, results, "targets-rows");
    const cell = matrix.at("T000001", "source-a");
    expect(cell).toMatchObject({ sent: 2, received: 1, lossPercent: 50, min: 10, avg: 10, max: 10 });
    expect(cell?.samples).toEqual([
      { seq: 1, rtt: 10, ok: true },
      { seq: 2, rtt: undefined, ok: false },
    ]);
    expect(matrix.at("T000002", "source-b")).toMatchObject({ sent: 0, received: 0 });
  });

  it("transposes without changing the cells", () => {
    const matrix = buildPingMatrix(task, results, "sources-rows");
    expect(matrix.rows.map((row) => row.label)).toEqual(["source-a", "source-b"]);
    expect(matrix.cols.map((col) => col.label)).toEqual(["one.example", "192.0.2.2"]);
    expect(matrix.at("source-a", "T000001")?.avg).toBe(10);
    expect(matrix.at("source-b", "T000002")?.sent).toBe(0);
  });

  it("marks the fastest cell in a row only when the row differs", () => {
    const matrix = buildPingMatrix(task, results, "targets-rows");
    expect([...matrix.best]).toEqual([cellKey("source-a", "T000001")]);
    const uniform = buildPingMatrix(
      task,
      aggregatePingEvents(task, [
        probeEvent({ task, seq: 1, sourceIndex: 0, targetIndex: 0, sample: 1, rttNS: [10_000_000], replies: [reply("192.0.2.1")] }),
        probeEvent({ task, seq: 2, sourceIndex: 1, targetIndex: 0, sample: 1, rttNS: [10_000_000], replies: [reply("192.0.2.1")] }),
      ]),
      "targets-rows",
    );
    expect(uniform.best.size).toBe(0);
  });

  it("summarizes the reporting cells", () => {
    const matrix = buildPingMatrix(task, results, "targets-rows");
    expect(matrix.totals).toMatchObject({ cells: 4, started: 3, avg: 20 });
    expect(matrix.totals.lossPercent).toBeCloseTo(50 / 3, 5);
  });
});

describe("sortRows", () => {
  const matrix = buildPingMatrix(task, results, "targets-rows");

  it("sorts ascending and descending by one column", () => {
    expect(sortRows(matrix, "source-a", "asc").map((row) => row.id)).toEqual(["T000001", "T000002"]);
    expect(sortRows(matrix, "source-a", "desc").map((row) => row.id)).toEqual(["T000002", "T000001"]);
  });

  it("keeps rows without a reply last in both directions", () => {
    expect(sortRows(matrix, "source-b", "asc").map((row) => row.id)).toEqual(["T000001", "T000002"]);
    expect(sortRows(matrix, "source-b", "desc").map((row) => row.id)).toEqual(["T000001", "T000002"]);
  });

  it("returns the original order without a column", () => {
    expect(sortRows(matrix, undefined, "none")).toBe(matrix.rows);
  });
});

describe("matrixToText", () => {
  it("renders a tab-separated table with loss and missing cells", () => {
    const matrix = buildPingMatrix(task, results, "targets-rows");
    expect(matrixToText(matrix).split("\n")).toEqual([
      "Target\tSOURCE-A\tSOURCE-B",
      "one.example\t10.0 ms (50% loss)\t20.0 ms",
      "192.0.2.2\t30.0 ms\t…",
    ]);
  });
});

describe("TCP Ping matrix", () => {
  const tcpTask = tcpTaskFixture();
  const tcpResults = aggregatePingEvents(tcpTask, [
    probeEvent({ task: tcpTask, seq: 1, sample: 1, type: "probe.tcp.result.v1", replies: [tcpReply()], rttNS: [15_000_000], outcomeRTTMS: 15 }),
    probeEvent({ task: tcpTask, seq: 2, sample: 2, type: "probe.tcp.result.v1", status: "timeout" }),
    probeEvent({ task: tcpTask, seq: 3, sourceIndex: 1, sample: 1, type: "probe.tcp.result.v1", replies: [tcpReply()], rttNS: [25_000_000], outcomeRTTMS: 25 }),
  ]);

  it("labels targets with their ports and keeps matrix statistics", () => {
    const matrix = buildPingMatrix(tcpTask, tcpResults, "targets-rows");
    expect(matrix.rows.map((row) => row.label)).toEqual(["one.example:443", "[2001:db8::2]:8443"]);
    expect(matrix.at("T000001", "source-a")).toMatchObject({ sent: 2, received: 1, lossPercent: 50, avg: 15 });
    expect(matrix.at("T000001", "source-a")?.samples).toEqual([
      { seq: 1, rtt: 15, ok: true },
      { seq: 2, rtt: undefined, ok: false },
    ]);
    expect(matrix.at("T000001", "source-b")).toMatchObject({ sent: 1, received: 1, avg: 25 });
    expect([...matrix.best]).toEqual([cellKey("source-a", "T000001")]);
  });

  it("exports port-qualified targets as text", () => {
    const matrix = buildPingMatrix(tcpTask, tcpResults, "targets-rows");
    expect(matrixToText(matrix).split("\n")).toEqual([
      "Target\tSOURCE-A\tSOURCE-B",
      "one.example:443\t15.0 ms (50% loss)\t25.0 ms",
      "[2001:db8::2]:8443\t…\t…",
    ]);
  });
});
