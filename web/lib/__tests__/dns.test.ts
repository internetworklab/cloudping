import { describe, expect, it } from "vitest";
import { dnsEvent, dnsTaskFixture } from "../../apis/__tests__/fixtures";
import { aggregateDNSEvents } from "../../apis/task-results";
import type { TaskError } from "../../apis/task-types";
import { buildDNSModel, dnsStatusLabel, dnsStatusTone, dnsToText, dnsTransportLabel } from "../dns";

const task = dnsTaskFixture();
const timeoutError: TaskError = {
  code: "dns_reply_timeout", message: "the DNS resolver did not respond before the query deadline",
  source: "agent", attribution: "unknown", confidence: "unattributed", stage: "receive",
  scope: "observation", terminal: true, retry_hint: "unknown",
};

describe("DNS view model", () => {
  it("describes every planned cell before any result arrives", () => {
    const model = buildDNSModel(task, aggregateDNSEvents(task, []));
    expect(model.cells).toHaveLength(4);
    expect(model.cells[0]).toMatchObject({
      sourceName: "source-a", query: "example.com", resolver: "1.1.1.1:53",
      queryType: "a", transport: "udp", sent: 0, replied: 0, expected: 2,
    });
    expect(model.cells[0].samples).toEqual([]);
    const text = dnsToText(model);
    expect(text).toContain("source-a → example.com @ 1.1.1.1:53 · A over UDP");
    expect(text).toContain("no result yet");
  });

  it("collects rounds, distinct answers and truncation", () => {
    const results = aggregateDNSEvents(task, [
      dnsEvent({ task, seq: 1, sample: 1, payload: { rcode: "NOERROR", answers: ["1.2.3.4"], elapsed_ns: 10_000_000 } }),
      dnsEvent({
        task, seq: 2, sample: 2,
        payload: { rcode: "NOERROR", answers: ["1.2.3.4", "5.6.7.8"], answers_truncated: true, elapsed_ns: 20_000_000 },
      }),
    ]);
    const cell = buildDNSModel(task, results).cells[0];
    expect(cell.samples.map((sample) => sample.sampleSeq)).toEqual([1, 2]);
    expect(cell.answers).toEqual(["1.2.3.4", "5.6.7.8"]);
    expect(cell.answersTruncated).toBe(true);
    expect(cell.latest?.sampleSeq).toBe(2);
    expect(cell.min).toBe(10);
    expect(cell.max).toBe(20);
  });

  it("labels statuses without turning NXDOMAIN into a failure", () => {
    expect(dnsStatusLabel({ status: "ok", rcode: "NOERROR" })).toBe("NOERROR");
    expect(dnsStatusLabel({ status: "ok" })).toBe("NOERROR");
    expect(dnsStatusLabel({ status: "timeout" })).toBe("TIMEOUT");
    expect(dnsStatusLabel({ status: "nxdomain", rcode: "NXDOMAIN" })).toBe("NXDOMAIN");
    expect(dnsStatusTone({ status: "ok" })).toBe("ok");
    expect(dnsStatusTone({ status: "nxdomain" })).toBe("neutral");
    expect(dnsStatusTone({ status: "timeout" })).toBe("warning");
    expect(dnsStatusTone({ status: "servfail" })).toBe("warning");
    expect(dnsStatusTone({ status: "error" })).toBe("error");
  });

  it("names plain and secure transports", () => {
    expect(dnsTransportLabel("udp")).toBe("UDP");
    expect(dnsTransportLabel("tcp")).toBe("TCP");
    expect(dnsTransportLabel("tls")).toBe("DoT");
    expect(dnsTransportLabel("http/2")).toBe("DoH (HTTP/2)");
    expect(dnsTransportLabel("http/3")).toBe("DoH (HTTP/3)");
  });

  it("exports one text line per round with answers and structured errors", () => {
    const results = aggregateDNSEvents(task, [
      dnsEvent({ task, seq: 1, sample: 1, payload: { rcode: "NOERROR", answers: ["1.2.3.4"], elapsed_ns: 10_000_000 } }),
      dnsEvent({ task, seq: 2, sample: 2, status: "timeout", error: timeoutError, payload: { elapsed_ns: 3_000_000_000 } }),
    ]);
    const text = dnsToText(buildDNSModel(task, results));
    expect(text).toContain("#1  NOERROR");
    expect(text).toContain("1.2.3.4");
    expect(text).toContain("#2  TIMEOUT");
    expect(text).toContain("dns_reply_timeout: the DNS resolver did not respond before the query deadline");
  });
});
