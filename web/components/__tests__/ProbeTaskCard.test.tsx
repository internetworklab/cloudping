import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import { taskFixture } from "../../apis/__tests__/fixtures";
import type { StreamConnectionState } from "../../apis/task-stream";
import type { Task } from "../../apis/task-types";
import { useTaskEvents } from "../../apis/useTaskEvents";
import { ProbeTaskCard } from "../ProbeTaskCard";

vi.mock("../../apis/useTaskEvents", () => ({ useTaskEvents: vi.fn() }));

const streamError = "Task DataChannel closed before stream.end.v1";

function render(task: Task, connection: StreamConnectionState, cursor: number, error?: string): string {
  vi.mocked(useTaskEvents).mockReturnValue({ events: [], connection, cursor, streamError: error, transport: "webtransport" });
  return renderToStaticMarkup(
    <QueryClientProvider client={new QueryClient()}>
      <ProbeTaskCard task={task} expanded onToggle={() => {}} onHide={() => {}} onStatusChange={() => {}} />
    </QueryClientProvider>,
  );
}

afterEach(() => { vi.mocked(useTaskEvents).mockReset(); });

describe("ProbeTaskCard connection states", () => {
  it("shows a reconnect only through the StatusPill", () => {
    const markup = render(taskFixture(), "reconnecting", 417, streamError);
    expect(markup).toContain("Reconnecting…");
    expect(markup).not.toContain("Connection lost");
    expect(markup).not.toContain("resuming after event");
    expect(markup).not.toContain("417");
    expect(markup).not.toContain(streamError);
    // No Alert at all: the pill is the whole message.
    expect(markup).not.toContain("MuiAlert");
  });

  it("still reports a stream that failed for good", () => {
    const markup = render(taskFixture(), "error", 3, "Hub rejected Task RTC offer (not_found): unknown task");
    expect(markup).toContain("MuiAlert-colorError");
    expect(markup).toContain("Hub rejected Task RTC offer (not_found): unknown task");
    expect(markup).not.toContain("Reconnecting…");
  });

  it("keeps the live status and the Stop action while streaming", () => {
    const markup = render(taskFixture(), "ready", 2);
    expect(markup).toContain("Live");
    expect(markup).toContain("Stop");
    expect(markup).not.toContain("MuiAlert");
  });
});
