import { afterEach, describe, expect, it, vi } from "vitest";
import { cancelTask, createTask, listRecentTasks, listSources, mergeRestoredTasks } from "../task-client";
import { createTaskRequest, initialProbeTaskDraft } from "../task-request";
import { dnsTaskFixture, taskFixture } from "./fixtures";

const request = createTaskRequest({ ...initialProbeTaskDraft, sources: ["source-a"], targetsInput: "one.example" });

afterEach(() => vi.unstubAllGlobals());

describe("Task HTTP client", () => {
  it("posts a structured spec with the exact Idempotency-Key", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify(taskFixture()), { status: 201 }));
    vi.stubGlobal("fetch", fetchMock);
    await createTask(request, "submission-1");
    expect(fetchMock).toHaveBeenCalledWith("/api/v1/tasks", expect.objectContaining({
      method: "POST",
      headers: { "Content-Type": "application/json", "Idempotency-Key": "submission-1" },
      body: JSON.stringify(request),
    }));
  });

  it("uses Source DTOs, restores DNS Tasks and still hides HTTP", async () => {
    const dns = { ...taskFixture(), task_id: "dns-task", kind: "dns" };
    const http = { ...taskFixture(), task_id: "http-task", kind: "http" };
    vi.stubGlobal("fetch", vi.fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ items: [{ source_id: "source-a", node_name: "source-a", capabilities: ["ping"] }] })))
      .mockResolvedValueOnce(new Response(JSON.stringify({ items: [taskFixture(), dns, http] }))));
    expect(await listSources()).toHaveLength(1);
    expect((await listRecentTasks()).map((task) => task.task_id)).toEqual(["task-1", "dns-task"]);
  });

  it("posts a DNS Task with spec.dns and no L4 fields", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify(dnsTaskFixture()), { status: 201 }));
    vi.stubGlobal("fetch", fetchMock);
    const dnsRequest = createTaskRequest({
      ...initialProbeTaskDraft,
      kind: "dns",
      sources: ["source-a"],
      targetsInput: "example.com",
      dnsResolvers: "1.1.1.1",
    });
    await createTask(dnsRequest, "submission-2");
    const body = JSON.parse(fetchMock.mock.calls[0][1].body);
    expect(body.kind).toBe("dns");
    expect(body.spec.targets).toEqual([{ kind: "dns", input: "example.com" }]);
    expect(body.spec.dns).toEqual({ resolvers: [{ address: "1.1.1.1" }], query_type: "a", transport: "udp" });
    expect(body.spec).not.toHaveProperty("l4_packet_type");
    expect(body.spec).not.toHaveProperty("prefer_v4");
    expect(body.spec).not.toHaveProperty("first_ttl");
  });

  it("requests real remote cancellation rather than local deletion", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ ...taskFixture(), status: "cancelled" })));
    vi.stubGlobal("fetch", fetchMock);
    const result = await cancelTask("task/1");
    expect(fetchMock.mock.calls[0][0]).toBe("/api/v1/tasks/task%2F1/cancel");
    expect(fetchMock.mock.calls[0][1].method).toBe("POST");
    expect(result.status).toBe("cancelled");
  });

  it("merges restoration with newly created Tasks and keeps the newer revision", () => {
    const existing = { ...taskFixture(), task_id: "existing", revision: 1 };
    const running = { ...taskFixture(), task_id: "existing", revision: 2, status: "running" as const };
    const created = { ...taskFixture(), task_id: "created-during-restore" };
    const restoredOnly = { ...taskFixture(), task_id: "restored-only" };
    const merged = mergeRestoredTasks([existing, restoredOnly], [created, running]);
    expect(merged.map((task) => task.task_id)).toEqual(["created-during-restore", "existing", "restored-only"]);
    expect(merged.find((task) => task.task_id === "existing")?.revision).toBe(2);
  });
});
