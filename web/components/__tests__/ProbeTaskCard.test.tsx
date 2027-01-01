import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import { dnsEvent, dnsTaskFixture, taskFixture } from "../../apis/__tests__/fixtures";
import type { StreamConnectionState } from "../../apis/task-stream";
import type { Task, TaskError, TaskEvent } from "../../apis/task-types";
import { useTaskEvents } from "../../apis/useTaskEvents";
import { ProbeTaskCard } from "../ProbeTaskCard";

vi.mock("../../apis/useTaskEvents", () => ({ useTaskEvents: vi.fn() }));

const streamError = "Task DataChannel closed before stream.end.v1";

function render(task: Task, connection: StreamConnectionState, cursor: number, error?: string): string {
  return renderWithEvents(task, [], connection, cursor, error);
}

function renderWithEvents(
  task: Task,
  events: TaskEvent[],
  connection: StreamConnectionState,
  cursor: number,
  error?: string,
): string {
  vi.mocked(useTaskEvents).mockReturnValue({ events, connection, cursor, streamError: error, transport: "webtransport" });
  return renderToStaticMarkup(
    <QueryClientProvider client={new QueryClient()}>
      <ProbeTaskCard task={task} expanded onToggle={() => {}} onHide={() => {}} onStatusChange={() => {}} />
    </QueryClientProvider>,
  );
}

function renderCollapsed(task: Task): string {
  return renderToStaticMarkup(
    <QueryClientProvider client={new QueryClient()}>
      <ProbeTaskCard task={task} expanded={false} onToggle={() => {}} onHide={() => {}} onStatusChange={() => {}} />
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

describe("ProbeTaskCard DNS", () => {
  const task = dnsTaskFixture();
  const timeoutError: TaskError = {
    code: "dns_reply_timeout", message: "the DNS resolver did not respond before the query deadline",
    source: "agent", attribution: "unknown", confidence: "unattributed", stage: "receive",
    scope: "observation", terminal: true, retry_hint: "unknown",
  };

  it("summarizes query and resolver without falling back to ICMP", () => {
    const markup = renderCollapsed(task);
    expect(markup).toContain("dns");
    expect(markup).toContain("UDP");
    expect(markup).not.toContain("ICMP");
    // The Hub expands one name per resolver; the name is not repeated per target.
    expect(markup).toContain("example.com @ 1.1.1.1:53, 8.8.8.8:53");
    expect(markup).not.toContain("example.com, example.com");
  });

  it("renders rounds, answers, RCODEs and structured errors per cell", () => {
    const markup = renderWithEvents(task, [
      dnsEvent({ task, seq: 1, sample: 1, payload: { rcode: "NOERROR", answers: ["1.2.3.4"], elapsed_ns: 10_000_000 } }),
      dnsEvent({ task, seq: 2, sample: 2, status: "timeout", error: timeoutError, payload: { elapsed_ns: 3_000_000_000 } }),
    ], "ready", 2);
    expect(markup).toContain("example.com @ 1.1.1.1:53");
    expect(markup).toContain("1.2.3.4");
    expect(markup).toContain("NOERROR");
    expect(markup).toContain("TIMEOUT");
    expect(markup).toContain("dns_reply_timeout");
    expect(markup).not.toContain("ICMP");
  });

  it("shows NXDOMAIN as a measurement result rather than a failure", () => {
    const markup = renderWithEvents(task, [
      dnsEvent({ task, seq: 1, sample: 1, status: "nxdomain", payload: { rcode: "NXDOMAIN", elapsed_ns: 5_000_000 } }),
    ], "ready", 1);
    expect(markup).toContain("NXDOMAIN");
    expect(markup).not.toContain("MuiAlert-colorError");
  });
});
