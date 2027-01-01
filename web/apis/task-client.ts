import type { CreateTaskRequest } from "./task-request";
import type { SourceInfo, Task } from "./task-types";

const TASK_API_ROOT = "/api/v1";

export class HubAPIError extends Error {
  constructor(
    message: string,
    public readonly status: number,
    public readonly code?: string,
  ) {
    super(message);
    this.name = "HubAPIError";
  }
}

async function apiRequest<T>(path: string, init?: RequestInit): Promise<T> {
  const response = await fetch(path, init);
  if (!response.ok) {
    let message = `Request failed with HTTP ${response.status}`;
    let code: string | undefined;
    try {
      const problem = await response.json() as { detail?: string; title?: string; code?: string };
      message = problem.detail || problem.title || message;
      code = problem.code;
    } catch {
      // Keep the HTTP status when a proxy did not return a problem document.
    }
    throw new HubAPIError(message, response.status, code);
  }
  return await response.json() as T;
}

export async function listSources(signal?: AbortSignal): Promise<SourceInfo[]> {
  const page = await apiRequest<{ items: SourceInfo[] }>(`${TASK_API_ROOT}/sources`, { signal });
  return page.items;
}

export async function listRecentTasks(limit = 50, signal?: AbortSignal): Promise<Task[]> {
  const page = await apiRequest<{ items: Task[]; next_cursor?: string }>(
    `${TASK_API_ROOT}/tasks?limit=${limit}`,
    { signal },
  );
  // DNS Tasks are restored with everything else; HTTP has no Web surface yet.
  return page.items.filter((task) => task.kind === "ping" || task.kind === "traceroute" || task.kind === "dns");
}

export function mergeRestoredTasks(restored: Task[], current: Task[]): Task[] {
  const merged = new Map(current.map((task) => [task.task_id, task]));
  for (const task of restored) {
    const existing = merged.get(task.task_id);
    if (!existing || task.revision > existing.revision) merged.set(task.task_id, task);
  }
  return Array.from(merged.values());
}

export function createTask(request: CreateTaskRequest, idempotencyKey: string, signal?: AbortSignal): Promise<Task> {
  if (!idempotencyKey) return Promise.reject(new Error("An Idempotency-Key is required"));
  return apiRequest<Task>(`${TASK_API_ROOT}/tasks`, {
    method: "POST",
    headers: { "Content-Type": "application/json", "Idempotency-Key": idempotencyKey },
    body: JSON.stringify(request),
    signal,
  });
}

export function cancelTask(taskID: string, signal?: AbortSignal): Promise<Task> {
  return apiRequest<Task>(`${TASK_API_ROOT}/tasks/${encodeURIComponent(taskID)}/cancel`, {
    method: "POST",
    signal,
  });
}
