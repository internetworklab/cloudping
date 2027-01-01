import { describe, expect, it } from "vitest";
import { formatEndpoint, isTCPReply, tcpFacts, tcpFlags } from "../tcp";

const synAck = {
  peer: "192.0.2.1", last_hop: true, ip_protocol: 6,
  peer_port: 443, mss: 1460, tcp_header_len: 24, tcp_syn: true, tcp_ack: true,
};

describe("isTCPReply", () => {
  it("recognizes TCP Ping evidence", () => {
    expect(isTCPReply(synAck)).toBe(true);
    expect(isTCPReply({ peer: "192.0.2.1", last_hop: true, peer_port: 443 })).toBe(true);
    expect(isTCPReply({ peer: "192.0.2.1", last_hop: true, tcp_rst: true })).toBe(true);
  });

  it("does not mistake ICMP or UDP replies for TCP", () => {
    expect(isTCPReply({ peer: "192.0.2.1", last_hop: true, ip_protocol: 1, icmp_type: 0, icmp_code: 0 })).toBe(false);
    expect(isTCPReply({ peer: "192.0.2.1", last_hop: true, ip_protocol: 17 })).toBe(false);
    expect(isTCPReply({ peer: "192.0.2.1", last_hop: true })).toBe(false);
  });
});

describe("formatEndpoint", () => {
  it("appends the peer port", () => {
    expect(formatEndpoint("192.0.2.1", 443)).toBe("192.0.2.1:443");
    expect(formatEndpoint("one.example", 8443)).toBe("one.example:8443");
  });

  it("brackets IPv6 literals", () => {
    expect(formatEndpoint("2001:db8::1", 443)).toBe("[2001:db8::1]:443");
    expect(formatEndpoint("[2001:db8::1]", 443)).toBe("[2001:db8::1]:443");
  });

  it("returns the peer alone without a usable port", () => {
    expect(formatEndpoint("192.0.2.1")).toBe("192.0.2.1");
    expect(formatEndpoint("192.0.2.1", 0)).toBe("192.0.2.1");
    expect(formatEndpoint("192.0.2.1", 65_536)).toBe("192.0.2.1");
    expect(formatEndpoint("192.0.2.1", 443.5)).toBe("192.0.2.1");
  });
});

describe("tcpFlags", () => {
  it("lists the reported flags in wire order", () => {
    expect(tcpFlags(synAck)).toBe("SYN+ACK");
    expect(tcpFlags({ peer: "192.0.2.1", last_hop: true, tcp_rst: true })).toBe("RST");
    expect(tcpFlags({ peer: "192.0.2.1", last_hop: true, tcp_syn: true, tcp_ack: true, tcp_rst: true })).toBe("SYN+ACK+RST");
  });

  it("is empty when no flag was reported", () => {
    expect(tcpFlags({ peer: "192.0.2.1", last_hop: true, ip_protocol: 6 })).toBe("");
    expect(tcpFlags({ peer: "192.0.2.1", last_hop: true, tcp_syn: false, tcp_ack: false, tcp_rst: false })).toBe("");
  });
});

describe("tcpFacts", () => {
  it("summarizes flags, MSS and TCP header length", () => {
    expect(tcpFacts(synAck)).toEqual(["SYN+ACK", "MSS 1460", "TCP header 24 B"]);
  });

  it("omits values the reply does not carry", () => {
    expect(tcpFacts({ peer: "192.0.2.1", last_hop: true, tcp_ack: true, mss: 536 })).toEqual(["ACK", "MSS 536"]);
    expect(tcpFacts({ peer: "192.0.2.1", last_hop: true, tcp_header_len: 20 })).toEqual(["TCP header 20 B"]);
    // A reported zero is a value, not a missing field.
    expect(tcpFacts({ peer: "192.0.2.1", last_hop: true, mss: 0 })).toEqual(["MSS 0"]);
    expect(tcpFacts({ peer: "192.0.2.1", last_hop: true })).toEqual([]);
  });
});
