import { describe, expect, it } from "vitest";
import {
  createTaskRequest,
  initialProbeTaskDraft,
  sourceSupportsProbe,
  splitTargets,
  tcpTargetProblem,
  validateProbeTargets,
  withProbeTransport,
} from "../task-request";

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

describe("TCP Ping requests", () => {
  it("creates kind=ping with l4_packet_type=tcp and host:port targets", () => {
    const request = createTaskRequest({
      ...initialProbeTaskDraft,
      sources: ["source-a"],
      targetsInput: "one.example:443, [2001:db8::1]:8443",
      l4PacketType: "tcp",
    });
    expect(request).toEqual({
      kind: "ping", client: { name: "web" },
      spec: {
        sources: [{ node_name: "source-a" }],
        targets: [{ kind: "host", input: "one.example:443" }, { kind: "host", input: "[2001:db8::1]:8443" }],
        l4_packet_type: "tcp", count: 4, interval_ms: 1000, pkt_timeout_ms: 3000,
      },
    });
  });

  it("accepts the endpoint forms the Hub accepts", () => {
    for (const target of [
      "example.com:443",
      "1.1.1.1:443",
      "1.1.1.1:65535",
      "example.com:00443",
      "EXAMPLE.com.:443",
      "host_with_underscore.example:1",
      "[2001:db8::1]:443",
      "[::ffff:1.2.3.4]:80",
    ]) {
      expect(tcpTargetProblem(target), target).toBeUndefined();
    }
  });

  it("rejects malformed TCP targets with a specific reason", () => {
    const cases: [string, string][] = [
      ["example.com", "use host:port or [IPv6]:port"],
      ["2001:db8::1:443", "use host:port or [IPv6]:port"],
      ["example.com:443:80", "use host:port or [IPv6]:port"],
      ["example.com:", "a port is required"],
      ["example.com:https", "the port must be a decimal integer between 1 and 65535"],
      ["example.com:0", "the port must be between 1 and 65535"],
      ["example.com:65536", "the port must be between 1 and 65535"],
      ["example.com:99999999999999999999999", "the port must be between 1 and 65535"],
      ["[1.1.1.1]:443", "brackets are only valid around an IPv6 address"],
      ["[example.com]:443", "brackets are only valid around an IPv6 address"],
      ["[]:443", "brackets are only valid around an IPv6 address"],
      ["exa mple.com:443", "the host is neither a valid IP address nor hostname"],
      ["-bad.example:443", "the host is neither a valid IP address nor hostname"],
      ["bad-.example:443", "the host is neither a valid IP address nor hostname"],
      ["bad/example:443", "the host is neither a valid IP address nor hostname"],
      ["user@host:443", "the host is neither a valid IP address nor hostname"],
    ];
    for (const [target, reason] of cases) {
      expect(tcpTargetProblem(target), target).toBe(reason);
      expect(() => validateProbeTargets([target], "ping", "tcp"), target).toThrow(`Invalid TCP target “${target}”: ${reason}`);
      expect(() =>
        createTaskRequest({ ...initialProbeTaskDraft, sources: ["a"], targetsInput: target, l4PacketType: "tcp" }),
      ).toThrow(reason);
    }
  });

  it("keeps ports exclusive to TCP Ping", () => {
    for (const transport of ["icmp", "udp"] as const) {
      expect(() => validateProbeTargets(["example.com:443"], "ping", transport)).toThrow("must not include a port");
      expect(() => validateProbeTargets(["1.1.1.1:443"], "ping", transport)).toThrow("must not include a port");
      expect(() => validateProbeTargets(["[2001:db8::1]:443"], "ping", transport)).toThrow("must not include a port");
      expect(() => validateProbeTargets(["example.com", "2001:db8::1"], "ping", transport)).not.toThrow();
      expect(() => validateProbeTargets(["[2001:db8::1]"], "ping", transport)).toThrow("must not be bracketed");
    }
    expect(() => validateProbeTargets(["example.com:443"], "traceroute", "icmp")).toThrow("Traceroute target");
    expect(() =>
      createTaskRequest({ ...initialProbeTaskDraft, kind: "traceroute", sources: ["a"], targetsInput: "one.example", l4PacketType: "tcp" }),
    ).toThrow("Traceroute supports ICMP or UDP, not TCP");
  });

  it("requires the Ping capability plus the selected transport", () => {
    expect(sourceSupportsProbe(["ping"], "icmp")).toBe(true);
    expect(sourceSupportsProbe(["tcp"], "icmp")).toBe(false);
    expect(sourceSupportsProbe(["ping"], "udp")).toBe(false);
    expect(sourceSupportsProbe(["ping", "udp"], "udp")).toBe(true);
    expect(sourceSupportsProbe(["ping"], "tcp")).toBe(false);
    expect(sourceSupportsProbe(["ping", "udp"], "tcp")).toBe(false);
    expect(sourceSupportsProbe(["tcp"], "tcp")).toBe(false);
    expect(sourceSupportsProbe(["ping", "tcp"], "tcp")).toBe(true);
  });
});
