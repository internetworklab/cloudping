import { describe, expect, it } from "vitest";
import {
  createTaskRequest,
  dnsExpandedTargetCount,
  dnsQueryProblem,
  dnsResolverProblem,
  initialProbeTaskDraft,
  sourceSupportsDNS,
  sourceSupportsProbe,
  splitDNSResolvers,
  splitTargets,
  tcpTargetProblem,
  validateProbeTargets,
  withProbeTransport,
  type ProbeTaskDraft,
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

describe("DNS Task requests", () => {
  const dns = (overrides: Partial<ProbeTaskDraft> = {}): ProbeTaskDraft => ({
    ...initialProbeTaskDraft,
    kind: "dns",
    sources: ["source-a"],
    targetsInput: "example.com",
    dnsResolvers: "1.1.1.1",
    ...overrides,
  });

  it("creates kind=dns with spec.dns, DNS targets and the A/UDP defaults", () => {
    expect(createTaskRequest(dns())).toEqual({
      kind: "dns", client: { name: "web" },
      spec: {
        sources: [{ node_name: "source-a" }],
        targets: [{ kind: "dns", input: "example.com" }],
        dns: { resolvers: [{ address: "1.1.1.1" }], query_type: "a", transport: "udp" },
        count: 4, interval_ms: 1000, pkt_timeout_ms: 3000,
      },
    });
  });

  it("ignores Ping-only draft fields instead of sending them", () => {
    const spec = createTaskRequest(dns({ l4PacketType: "tcp", ipPreference: "v6", firstTTL: "3", maxHops: "9" })).spec;
    expect(spec).not.toHaveProperty("l4_packet_type");
    expect(spec).not.toHaveProperty("prefer_v4");
    expect(spec).not.toHaveProperty("prefer_v6");
    expect(spec).not.toHaveProperty("first_ttl");
    expect(spec).not.toHaveProperty("max_hops");
  });

  it("rejects a continuous count and out-of-range parameters", () => {
    expect(() => createTaskRequest(dns({ count: "-1" }))).toThrow("Count");
    expect(() => createTaskRequest(dns({ count: "0" }))).toThrow("Count");
    expect(() => createTaskRequest(dns({ intervalMS: "0" }))).toThrow("Interval");
    expect(() => createTaskRequest(dns({ packetTimeoutMS: "9" }))).toThrow("Packet timeout");
    expect(() => createTaskRequest(dns({ packetTimeoutMS: "10001" }))).toThrow("Packet timeout");
    expect(() => createTaskRequest(dns({ sources: [] }))).toThrow("source");
    expect(() => createTaskRequest(dns({ targetsInput: " , " }))).toThrow("target");
    expect(() => createTaskRequest(dns({ dnsResolvers: "  " }))).toThrow("resolver");
    expect(createTaskRequest(dns({ packetTimeoutMS: "10" })).spec.pkt_timeout_ms).toBe(10);
    expect(createTaskRequest(dns({ packetTimeoutMS: "10000" })).spec.pkt_timeout_ms).toBe(10_000);
  });

  it("keeps a per-resolver server name only for secure transports", () => {
    const dot = createTaskRequest(dns({ dnsTransport: "tls", dnsResolvers: "1.1.1.1 dns.google\n8.8.8.8" }));
    expect(dot.spec.dns).toEqual({
      resolvers: [{ address: "1.1.1.1", server_name: "dns.google" }, { address: "8.8.8.8" }],
      query_type: "a", transport: "tls",
    });
    expect(() => createTaskRequest(dns({ dnsResolvers: "1.1.1.1 dns.google" }))).toThrow("server name");
  });

  it("requires an IP-literal HTTPS URL for DoH", () => {
    const doh = createTaskRequest(dns({ dnsTransport: "http/2", dnsResolvers: "https://1.1.1.1/dns-query" }));
    expect(doh.spec.dns?.resolvers).toEqual([{ address: "https://1.1.1.1/dns-query" }]);
    expect(() => createTaskRequest(dns({ dnsTransport: "http/3", dnsResolvers: "https://dns.google/dns-query" }))).toThrow("IP address literal");
    expect(() => createTaskRequest(dns({ dnsTransport: "http/2", dnsResolvers: "1.1.1.1" }))).toThrow("HTTPS");
  });

  it("accepts the resolver endpoint forms the Hub accepts", () => {
    for (const address of ["1.1.1.1", "1.1.1.1:5353", "2001:4860:4860::8888", "[2001:4860:4860::8888]:53"]) {
      expect(dnsResolverProblem({ address }, "udp"), address).toBeUndefined();
    }
    expect(dnsResolverProblem({ address: "tls://1.1.1.1" }, "tls")).toBeUndefined();
    expect(dnsResolverProblem({ address: "tls://1.1.1.1" }, "udp")).toContain("tls://");
    expect(dnsResolverProblem({ address: "dns.google" }, "udp")).toContain("IP");
    expect(dnsResolverProblem({ address: "1.1.1.1:0" }, "udp")).toContain("port");
    expect(dnsResolverProblem({ address: "1.1.1.1:70000" }, "udp")).toContain("port");
    expect(dnsResolverProblem({ address: "[1.1.1.1]:53" }, "udp")).toContain("IP");
  });

  it("validates query names per query type", () => {
    expect(dnsQueryProblem("Example.COM.", "a")).toBeUndefined();
    // Digit-only labels are valid hostnames, exactly like on the Hub.
    expect(dnsQueryProblem("1.1.1.1", "a")).toBeUndefined();
    expect(dnsQueryProblem("bad host", "a")).toContain("hostname");
    expect(dnsQueryProblem("-bad.example", "a")).toContain("hostname");
    expect(dnsQueryProblem("1.1.1.1", "ptr")).toBeUndefined();
    expect(dnsQueryProblem("4.3.2.1.in-addr.arpa.", "ptr")).toBeUndefined();
    expect(dnsQueryProblem("example.com", "ptr")).toContain("reverse");
    expect(() => createTaskRequest(dns({ dnsQueryType: "ptr" }))).toThrow("reverse");
  });

  it("counts the Hub's name x resolver expansion against the cell limit", () => {
    expect(dnsExpandedTargetCount(["a.example", "b.example"], [{ address: "1.1.1.1" }, { address: "8.8.8.8" }])).toBe(4);
    expect(dnsExpandedTargetCount(["a.example", "A.EXAMPLE."], [{ address: "1.1.1.1" }, { address: "1.1.1.1" }])).toBe(1);
    const sources = Array.from({ length: 65 }, (_, index) => `source-${index}`);
    expect(() => createTaskRequest(dns({ sources, targetsInput: "a.example, b.example", dnsResolvers: "1.1.1.1, 8.8.8.8" })))
      .toThrow("256 source/target cells");
  });

  it("parses resolver text into addresses and optional server names", () => {
    expect(splitDNSResolvers("1.1.1.1, 8.8.8.8\n1.1.1.1 dns.google\n8.8.8.8")).toEqual([
      { address: "1.1.1.1" },
      { address: "8.8.8.8" },
      { address: "1.1.1.1", serverName: "dns.google" },
    ]);
  });

  it("keeps DoH resolvers whose paths differ only by case", () => {
    const resolvers = splitDNSResolvers("https://1.1.1.1/DNS\nhttps://1.1.1.1/dns");
    expect(resolvers).toEqual([{ address: "https://1.1.1.1/DNS" }, { address: "https://1.1.1.1/dns" }]);
    expect(dnsExpandedTargetCount(["example.com"], resolvers)).toBe(2);
    // An exact repeat is still one resolver.
    expect(dnsExpandedTargetCount(["example.com"], splitDNSResolvers("https://1.1.1.1/dns\nhttps://1.1.1.1/dns"))).toBe(1);
    const request = createTaskRequest(dns({
      dnsTransport: "http/2",
      dnsResolvers: "https://1.1.1.1/DNS, https://1.1.1.1/dns",
    }));
    expect(request.spec.dns?.resolvers).toEqual([
      { address: "https://1.1.1.1/DNS" },
      { address: "https://1.1.1.1/dns" },
    ]);
  });

  it("normalizes the server name like a hostname and leaves the address as written", () => {
    expect(splitDNSResolvers("1.1.1.1 DNS.Google.\n1.1.1.1 dns.google")).toEqual([
      { address: "1.1.1.1", serverName: "DNS.Google." },
    ]);
    // A query name stays canonical lower case.
    expect(dnsExpandedTargetCount(["Example.COM.", "example.com"], [{ address: "1.1.1.1" }])).toBe(1);
  });

  it("keys query and resolver pairs without separator collisions", () => {
    // A naive “query|address|server_name” join would alias these two pairs.
    expect(dnsExpandedTargetCount(["a"], [{ address: "b|c" }])).toBe(1);
    expect(dnsExpandedTargetCount(["a|b"], [{ address: "c" }])).toBe(1);
    expect(dnsExpandedTargetCount(["a", "a|b"], [{ address: "b|c" }, { address: "c" }])).toBe(4);
    // The same aliasing would silently drop one of these resolver entries.
    expect(splitDNSResolvers("a|b\na b")).toEqual([{ address: "a|b" }, { address: "a", serverName: "b" }]);
  });

  it("requires the DNS capability", () => {
    expect(sourceSupportsDNS(["dns"])).toBe(true);
    expect(sourceSupportsDNS(["ping", "tcp"])).toBe(false);
    expect(sourceSupportsDNS([])).toBe(false);
  });
});
