import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";
import type { SourceInfo } from "../../apis/task-types";
import { defaultDraft, defaultProbeOptions, type ComposerDraft } from "../../lib/draft";
import { Composer } from "../Composer";

// source-a only pings; source-b also runs TCP.
const A: SourceInfo = { source_id: "source-a", node_name: "source-a", capabilities: ["ping"] };
const B: SourceInfo = { source_id: "source-b", node_name: "source-b", capabilities: ["ping", "tcp"] };
const lost = "None of your selected locations can run TCP Ping right now. Choose locations to continue.";

function render(draft: ComposerDraft): string {
  const client = new QueryClient();
  client.setQueryData(["sources"], [A, B]);
  return renderToStaticMarkup(
    <QueryClientProvider client={client}>
      <Composer initialDraft={draft} onCreateProbe={async () => {}} onRunIpLookup={() => {}} onRunRouteLookup={() => {}} />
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
