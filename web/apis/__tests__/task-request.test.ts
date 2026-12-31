import { describe, expect, it } from "vitest";
import { createTaskRequest, initialProbeTaskDraft, splitTargets, withProbeTransport } from "../task-request";

describe("Task creation spec", () => {
  it("builds a bounded, deduplicated structured Ping request", () => {
    const request = createTaskRequest({
      ...initialProbeTaskDraft,
      sources: [" source-a ", "source-a", "source-b"],
      targetsInput: "one.example, 192.0.2.1\none.example",
      count: "8", intervalMS: "500", packetTimeoutMS: "2500",
      l4PacketType: "udp", ipPreference: "v4",
    });
    expect(request).toEqual({
      kind: "ping", client: { name: "web" },
      spec: {
        sources: [{ node_name: "source-a" }, { node_name: "source-b" }],
        targets: [{ kind: "host", input: "one.example" }, { kind: "host", input: "192.0.2.1" }],
        l4_packet_type: "udp", count: 8, interval_ms: 500, pkt_timeout_ms: 2500, prefer_v4: true,
      },
    });
    expect(request.spec).not.toHaveProperty("first_ttl");
    expect(request.spec).not.toHaveProperty("max_hops");
    expect(request.spec).not.toHaveProperty("resolver");
    expect(request.spec).not.toHaveProperty("pmtu");
  });

  it("adds only Traceroute hop parameters and IPv6 preference", () => {
    const request = createTaskRequest({
      ...initialProbeTaskDraft, kind: "traceroute", sources: ["source-a"],
      targetsInput: "one.example", firstTTL: "3", maxHops: "24", ipPreference: "v6",
    });
    expect(request.kind).toBe("traceroute");
    expect(request.spec.first_ttl).toBe(3);
    expect(request.spec.max_hops).toBe(24);
    expect(request.spec.prefer_v6).toBe(true);
  });

  it("rejects missing endpoints and invalid ranges", () => {
    expect(() => createTaskRequest({ ...initialProbeTaskDraft, sources: [], targetsInput: "example.com" })).toThrow("source");
    expect(() => createTaskRequest({ ...initialProbeTaskDraft, sources: ["a"], targetsInput: " , " })).toThrow("target");
    expect(() => createTaskRequest({ ...initialProbeTaskDraft, sources: ["a"], targetsInput: "example.com", count: "0" })).toThrow("Count");
    expect(() => createTaskRequest({ ...initialProbeTaskDraft, kind: "traceroute", sources: ["a"], targetsInput: "example.com", firstTTL: "20", maxHops: "10" })).toThrow("Maximum hops");
    expect(() => createTaskRequest({ ...initialProbeTaskDraft, kind: "traceroute", sources: ["a"], targetsInput: "one.example,two.example" })).toThrow("exactly one target");
  });

  it("splits comma and newline separated targets without duplicates", () => {
    expect(splitTargets(" a, b\na,,c ")).toEqual(["a", "b", "c"]);
  });

  it("clears previous Source selections when the probe transport changes", () => {
    const selected = { ...initialProbeTaskDraft, sources: ["icmp-only"] };
    expect(withProbeTransport(selected, "udp")).toMatchObject({ l4PacketType: "udp", sources: [] });
    expect(withProbeTransport(selected, "icmp")).toBe(selected);
  });
});
