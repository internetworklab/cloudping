import { describe, expect, it } from "vitest";
import { dnsRequirement, probeRequirement, resolveSourceSelection } from "../sources";

// source-a only pings; source-b also runs TCP; source-c runs every transport;
// source-d only resolves DNS.
const A = { node_name: "source-a", capabilities: ["ping"] };
const B = { node_name: "source-b", capabilities: ["ping", "tcp"] };
const C = { node_name: "source-c", capabilities: ["ping", "tcp", "udp"] };
const D = { node_name: "source-d", capabilities: ["dns"] };
const sources = [A, B, C, D];
const names = (selection: { capable: { node_name: string }[]; selected: string[] }) => ({
  capable: selection.capable.map((source) => source.node_name),
  selected: selection.selected,
});
const icmp = probeRequirement("ping", "icmp");
const udp = probeRequirement("ping", "udp");
const tcp = probeRequirement("ping", "tcp");
const traceroute = probeRequirement("traceroute", "icmp");
const dns = dnsRequirement();

describe("resolveSourceSelection", () => {
  it("never widens an explicit selection when the protocol changes", () => {
    expect(names(resolveSourceSelection([A, B], ["source-a"], icmp, 256))).toEqual({
      capable: ["source-a", "source-b"],
      selected: ["source-a"],
    });
    const tcpSelection = resolveSourceSelection([A, B], ["source-a"], tcp, 256);
    expect(names(tcpSelection)).toEqual({ capable: ["source-b"], selected: [] });
    expect(tcpSelection.problem).toEqual({
      reason: "selection-lost",
      message: "None of your selected locations can run TCP Ping right now. Choose locations to continue.",
    });
  });

  it("keeps the every-capable-location meaning of a null selection", () => {
    expect(names(resolveSourceSelection(sources, null, icmp, 256))).toEqual({
      capable: ["source-a", "source-b", "source-c"],
      selected: ["source-a", "source-b", "source-c"],
    });
    const tcpSelection = resolveSourceSelection(sources, null, tcp, 256);
    expect(names(tcpSelection)).toEqual({ capable: ["source-b", "source-c"], selected: ["source-b", "source-c"] });
    expect(tcpSelection.problem).toBeUndefined();
  });

  it("narrows an explicit selection to the locations that still fit", () => {
    const tcpSelection = resolveSourceSelection(sources, ["source-c", "source-a", "source-b"], tcp, 256);
    expect(tcpSelection.selected).toEqual(["source-c", "source-b"]);
    expect(tcpSelection.problem).toBeUndefined();
    expect(resolveSourceSelection(sources, ["source-a"], udp, 256).selected).toEqual([]);
  });

  it("blocks creation when no location supports the protocol", () => {
    expect(resolveSourceSelection([A, B], null, udp, 256).problem).toEqual({
      reason: "none-capable",
      message: "No connected locations support UDP Ping",
    });
    expect(resolveSourceSelection([A], ["source-a"], tcp, 256).problem?.reason).toBe("none-capable");
  });

  it("distinguishes an empty selection from no connected locations", () => {
    expect(resolveSourceSelection(sources, [], icmp, 256).problem).toEqual({
      reason: "selection-empty",
      message: "Select at least one location",
    });
    expect(resolveSourceSelection([], null, icmp, 256).problem).toEqual({
      reason: "none-connected",
      message: "No locations are connected yet",
    });
  });

  it("caps the selection by the cell limit and reports it only for every location", () => {
    const all = resolveSourceSelection(sources, null, icmp, 2);
    expect(all.selected).toEqual(["source-a", "source-b"]);
    expect(all.capped).toBe(true);
    const explicit = resolveSourceSelection(sources, ["source-c", "source-b", "source-a"], icmp, 2);
    expect(explicit.selected).toEqual(["source-c", "source-b"]);
    expect(explicit.capped).toBe(false);
    expect(resolveSourceSelection(sources, null, icmp, 0).selected).toHaveLength(1);
  });

  it("ignores duplicates and unknown names in a stored selection", () => {
    expect(resolveSourceSelection(sources, ["source-b", "source-b", "gone"], tcp, 256).selected).toEqual(["source-b"]);
    expect(resolveSourceSelection(sources, ["gone"], icmp, 256).problem?.reason).toBe("selection-lost");
  });

  it("names a Traceroute requirement by its own protocol", () => {
    // A DNS-only location cannot run Traceroute at all.
    expect(resolveSourceSelection([D], null, traceroute, 256).problem).toEqual({
      reason: "none-capable",
      message: "No connected locations support ICMP Traceroute",
    });
  });
});

describe("DNS source selection", () => {
  it("selects locations by the DNS capability, not by Ping", () => {
    expect(names(resolveSourceSelection(sources, null, dns, 256))).toEqual({
      capable: ["source-d"],
      selected: ["source-d"],
    });
    // A Ping-only location is never capable of running DNS.
    expect(resolveSourceSelection([A, B, C], null, dns, 256).problem).toEqual({
      reason: "none-capable",
      message: "No connected locations support DNS",
    });
  });

  it("narrows an explicit Ping selection instead of widening it", () => {
    const selection = resolveSourceSelection(sources, ["source-a", "source-d"], dns, 256);
    expect(names(selection)).toEqual({ capable: ["source-d"], selected: ["source-d"] });
    const lost = resolveSourceSelection(sources, ["source-a"], dns, 256);
    expect(lost.selected).toEqual([]);
    expect(lost.problem).toEqual({
      reason: "selection-lost",
      message: "None of your selected locations can run DNS right now. Choose locations to continue.",
    });
  });

  it("caps DNS locations by the expanded cell limit", () => {
    const capable = [
      { node_name: "dns-1", capabilities: ["dns"] },
      { node_name: "dns-2", capabilities: ["dns"] },
      { node_name: "dns-3", capabilities: ["dns"] },
    ];
    const capped = resolveSourceSelection(capable, null, dns, 2);
    expect(capped.selected).toEqual(["dns-1", "dns-2"]);
    expect(capped.capped).toBe(true);
  });
});
