import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type { SourceInfo } from "../../apis/task-types";
import { defaultDraft, defaultProbeOptions, type ComposerDraft } from "../../lib/draft";
import { Composer } from "../Composer";

// source-a only pings; source-b also runs TCP.
const A: SourceInfo = { source_id: "source-a", node_name: "source-a", capabilities: ["ping"] };
const B: SourceInfo = { source_id: "source-b", node_name: "source-b", capabilities: ["ping", "tcp"] };
const D: SourceInfo = { source_id: "source-d", node_name: "source-d", capabilities: ["dns"] };
const lost = "None of your selected locations can run TCP Ping right now. Choose locations to continue.";

function renderWith(sources: SourceInfo[], draft: ComposerDraft): string {
  const client = new QueryClient();
  client.setQueryData(["sources"], sources);
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <Composer initialDraft={draft} onCreateProbe={async () => {}} onRunIpLookup={() => {}} onRunRouteLookup={() => {}} />
    </QueryClientProvider>,
  );
}

const render = (draft: ComposerDraft): string => renderWith([A, B], draft);

function renderLayout(draft: ComposerDraft, optionsOpen: boolean): string {
  const client = new QueryClient();
  client.setQueryData(["sources"], [A, B, D]);
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <Composer
        initialDraft={draft}
        initialOptionsOpen={optionsOpen}
        onCreateProbe={async () => {}}
        onRunIpLookup={() => {}}
        onRunRouteLookup={() => {}}
      />
    </QueryClientProvider>,
  );
}

const tcp = (sources: string[] | null): ComposerDraft => ({
  ...defaultDraft,
  sources,
  options: { ...defaultProbeOptions, protocol: "tcp" },
});

describe("Composer location selection", () => {
  it("never sends a TCP Task to a location the user did not select", () => {
    // source-a was selected explicitly, then the protocol changed to TCP.
    const markup = render(tcp(["source-a"]));
    expect(markup).toContain(lost);
    expect(markup).toContain("No locations");
    expect(markup).not.toContain("source-b");
  });

  it("keeps an explicit selection that still fits the protocol", () => {
    const markup = render({ ...defaultDraft, sources: ["source-a"] });
    expect(markup).toContain("source-a");
    expect(markup).not.toContain(lost);
  });

  it("still means every capable location for a null selection", () => {
    // Nothing was picked: every location that supports the protocol is used.
    expect(render(tcp(null))).toContain("All 1 location");
    expect(render({ ...defaultDraft, sources: null })).toContain("All 2 locations");
    expect(render(tcp(null))).not.toContain(lost);
  });

  it("states when no location supports the protocol", () => {
    const client = new QueryClient();
    client.setQueryData(["sources"], [A]);
    const markup = renderToStaticMarkup(
      <QueryClientProvider client={client}>
        <Composer initialDraft={tcp(null)} onCreateProbe={async () => {}} onRunIpLookup={() => {}} onRunRouteLookup={() => {}} />
      </QueryClientProvider>,
    );
    expect(markup).toContain("No connected locations support TCP Ping");
  });
});

describe("Composer DNS", () => {
  const dns = (sources: string[] | null): ComposerDraft => ({ ...defaultDraft, tool: "dns", sources });

  it("offers DNS with a resolver field and filters locations by the DNS capability", () => {
    const markup = renderWith([A, B, D], dns(null));
    expect(markup).toContain("DNS");
    expect(markup).toContain("Resolvers");
    expect(markup).toContain("All 1 location");
    expect(markup).not.toContain("source-a");
  });

  it("states when no connected location can run DNS", () => {
    expect(renderWith([A, B], dns(null))).toContain("No connected locations support DNS");
  });

  it("narrows a Ping selection instead of widening it", () => {
    const markup = renderWith([A, B, D], dns(["source-a"]));
    expect(markup).toContain("None of your selected locations can run DNS right now. Choose locations to continue.");
    expect(markup).not.toContain("source-d");
  });

  it("summarizes the A/UDP defaults without a continuous or L4 option", () => {
    const markup = renderWith([A, D], dns(null));
    expect(markup).toContain("A · UDP");
    expect(markup).not.toContain("Continuous");
  });
});

describe("Composer action placement", () => {
  const cases: [string, ComposerDraft, string][] = [
    ["Ping", defaultDraft, "Protocol"],
    ["Traceroute", { ...defaultDraft, tool: "traceroute" }, "Protocol"],
    ["DNS", { ...defaultDraft, tool: "dns" }, "Query type"],
  ];

  it("keeps Run below the options panel while the panel is open", () => {
    for (const [label, draft, panel] of cases) {
      const markup = renderLayout(draft, true);
      const from = markup.indexOf("From");
      const options = markup.indexOf("Options");
      const panelIndex = markup.indexOf(panel);
      const run = markup.indexOf("Run");
      expect(from, label).toBeGreaterThan(-1);
      expect(options, label).toBeGreaterThan(from);
      expect(panelIndex, label).toBeGreaterThan(options);
      // Run closes the form; it is never left between the controls and the panel.
      expect(run, label).toBeGreaterThan(panelIndex);
      expect(markup.lastIndexOf("Run"), label).toBe(run);
      expect(markup, label).toContain('aria-expanded="true"');
    }
  });

  it("keeps Run as the last control when the panel is closed", () => {
    for (const [label, draft, panel] of cases) {
      const markup = renderLayout(draft, false);
      expect(markup, label).not.toContain(panel);
      expect(markup.indexOf("Run"), label).toBeGreaterThan(markup.indexOf("Options"));
      expect(markup, label).toContain('aria-expanded="false"');
    }
  });
});
