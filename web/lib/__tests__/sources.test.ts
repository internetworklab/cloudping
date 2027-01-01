import { describe, expect, it } from "vitest";
import { resolveSourceSelection } from "../sources";

// source-a only pings; source-b also runs TCP; source-c runs every transport.
const A = { node_name: "source-a", capabilities: ["ping"] };
const B = { node_name: "source-b", capabilities: ["ping", "tcp"] };
const C = { node_name: "source-c", capabilities: ["ping", "tcp", "udp"] };
const sources = [A, B, C];
const names = (selection: { capable: { node_name: string }[]; selected: string[] }) => ({
  capable: selection.capable.map((source) => source.node_name),
  selected: selection.selected,
});

describe("resolveSourceSelection", () => {
  it("never widens an explicit selection when the protocol changes", () => {
    expect(names(resolveSourceSelection([A, B], ["source-a"], "icmp", "Ping", 256))).toEqual({
      capable: ["source-a", "source-b"],
      selected: ["source-a"],
    });
    const tcp = resolveSourceSelection([A, B], ["source-a"], "tcp", "Ping", 256);
    expect(names(tcp)).toEqual({ capable: ["source-b"], selected: [] });
    expect(tcp.problem).toEqual({
      reason: "selection-lost",
      message: "None of your selected locations can run TCP Ping right now. Choose locations to continue.",
    });
  });

  it("keeps the every-capable-location meaning of a null selection", () => {
    expect(names(resolveSourceSelection(sources, null, "icmp", "Ping", 256))).toEqual({
      capable: ["source-a", "source-b", "source-c"],
      selected: ["source-a", "source-b", "source-c"],
    });
    const tcp = resolveSourceSelection(sources, null, "tcp", "Ping", 256);
    expect(names(tcp)).toEqual({ capable: ["source-b", "source-c"], selected: ["source-b", "source-c"] });
    expect(tcp.problem).toBeUndefined();
  });

  it("narrows an explicit selection to the locations that still fit", () => {
    const tcp = resolveSourceSelection(sources, ["source-c", "source-a", "source-b"], "tcp", "Ping", 256);
    expect(tcp.selected).toEqual(["source-c", "source-b"]);
    expect(tcp.problem).toBeUndefined();
    expect(resolveSourceSelection(sources, ["source-a"], "udp", "Traceroute", 256).selected).toEqual([]);
  });

  it("blocks creation when no location supports the protocol", () => {
    expect(resolveSourceSelection([A, B], null, "udp", "Ping", 256).problem).toEqual({
      reason: "none-capable",
      message: "No connected locations support UDP Ping",
    });
    expect(resolveSourceSelection([A], ["source-a"], "tcp", "Traceroute", 256).problem?.reason).toBe("none-capable");
  });

  it("distinguishes an empty selection from no connected locations", () => {
    expect(resolveSourceSelection(sources, [], "icmp", "Ping", 256).problem).toEqual({
      reason: "selection-empty",
      message: "Select at least one location",
    });
    expect(resolveSourceSelection([], null, "icmp", "Ping", 256).problem).toEqual({
      reason: "none-connected",
      message: "No locations are connected yet",
    });
  });

  it("caps the selection by the cell limit and reports it only for every location", () => {
    const all = resolveSourceSelection(sources, null, "icmp", "Ping", 2);
    expect(all.selected).toEqual(["source-a", "source-b"]);
    expect(all.capped).toBe(true);
    const explicit = resolveSourceSelection(sources, ["source-c", "source-b", "source-a"], "icmp", "Ping", 2);
    expect(explicit.selected).toEqual(["source-c", "source-b"]);
    expect(explicit.capped).toBe(false);
    expect(resolveSourceSelection(sources, null, "icmp", "Ping", 0).selected).toHaveLength(1);
  });

  it("ignores duplicates and unknown names in a stored selection", () => {
    expect(resolveSourceSelection(sources, ["source-b", "source-b", "gone"], "tcp", "Ping", 256).selected).toEqual(["source-b"]);
    expect(resolveSourceSelection(sources, ["gone"], "icmp", "Ping", 256).problem?.reason).toBe("selection-lost");
  });
});
