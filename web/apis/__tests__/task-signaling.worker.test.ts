import { beforeAll, describe, expect, it, vi } from "vitest";
import type { MainSignalingMessage, SignalingPayload, WorkerSignalingMessage } from "../task-signaling";

const sent: SignalingPayload[] = [];
const posted: WorkerSignalingMessage[] = [];
const connector = {
  kind: "websocket" as const,
  send: async (payload: SignalingPayload) => { sent.push(payload); },
  close: async () => {},
};

vi.mock("../task-signaling", () => ({
  fetchTaskSignalingTicket: async () => "ticket",
  connectSignaling: async () => connector,
}));

const scope = {
  postMessage: (message: WorkerSignalingMessage) => { posted.push(message); },
  onmessage: undefined as ((event: MessageEvent<MainSignalingMessage>) => void) | undefined,
};

const flush = () => new Promise<void>((resolve) => setTimeout(resolve, 0));
const deliver = (message: MainSignalingMessage) => scope.onmessage?.({ data: message } as MessageEvent<MainSignalingMessage>);

beforeAll(async () => {
  vi.stubGlobal("self", scope);
  await import("../task-signaling.worker");
});

describe("task signaling worker", () => {
  it("forwards candidates with the end-of-candidates flag intact", async () => {
    deliver({
      type: "start", watchID: "watch-1", attemptID: 1, taskID: "task-1", afterStreamSeq: 0, sessionID: "session-1",
      description: { type: "offer", sdp: "offer" },
      webTransportURL: "https://hub.example/api/wt", webSocketURL: "wss://hub.example/api/ws",
    });
    await flush();
    expect(posted).toContainEqual({ type: "transport", watchID: "watch-1", attemptID: 1, transport: "websocket" });
    expect(sent[0]).toMatchObject({ task_offer: { task_id: "task-1", after_stream_seq: 0, session_id: "session-1", token: "ticket" } });

    const host = { candidate: "candidate:1 1 UDP 2122252543 192.0.2.1 54321 typ host", sdpMid: "0", sdpMLineIndex: 0 };
    deliver({ type: "candidate", watchID: "watch-1", attemptID: 1, candidate: { protocol_version: "1.0", session_id: "session-1", candidate: host } });
    deliver({ type: "candidate", watchID: "watch-1", attemptID: 1, candidate: { protocol_version: "1.0", session_id: "session-1", candidate: null, end_of_candidates: true } });
    await flush();
    // The Hub receives the flag as sent and never an empty candidate without it.
    expect(sent.slice(1).map((payload) => JSON.parse(JSON.stringify(payload)))).toEqual([
      { task_candidate: { protocol_version: "1.0", session_id: "session-1", candidate: host } },
      { task_candidate: { protocol_version: "1.0", session_id: "session-1", candidate: null, end_of_candidates: true } },
    ]);

    // A candidate from a stale attempt is dropped.
    deliver({ type: "candidate", watchID: "watch-1", attemptID: 2, candidate: { protocol_version: "1.0", session_id: "session-1", candidate: null, end_of_candidates: true } });
    await flush();
    expect(sent).toHaveLength(3);
  });
});
