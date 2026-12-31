import { afterEach, describe, expect, it, vi } from "vitest";
import { NDJSONParser } from "../ndjson";
import { TaskStreamCursor, watchTaskEvents } from "../task-stream";
import type { MainSignalingMessage, WorkerSignalingMessage } from "../task-signaling";
import type { StreamMessage, TaskEvent } from "../task-types";
import { probeEvent } from "./fixtures";

function ready(after: number, latest = after, subscriptionID = "subscription"): StreamMessage {
  return {
    protocol_version: "1.0", message_type: "stream.ready.v1", task_id: "task-1", subscription_id: subscriptionID,
    requested_after_stream_seq: after, next_stream_seq: after + 1, latest_stream_seq: latest,
    history_complete: true, keyframe_url: `/api/v1/tasks/task-1/keyframe?as_of_stream_seq=${after}`,
  };
}
function eventMessage(sequence: number, subscriptionID = "subscription"): StreamMessage {
  return { protocol_version: "1.0", message_type: "event.v1", task_id: "task-1", subscription_id: subscriptionID, event: probeEvent({ seq: sequence, sample: sequence }) };
}
function end(latest: number, subscriptionID = "subscription"): StreamMessage {
  return { protocol_version: "1.0", message_type: "stream.end.v1", task_id: "task-1", subscription_id: subscriptionID, latest_stream_seq: latest };
}

describe("NDJSON framing used by independent query APIs", () => {
  it("parses arbitrary chunk splits, CRLF, blank lines and a trailing record", () => {
    const input = `${JSON.stringify(ready(0))}\r\n\n${JSON.stringify(eventMessage(1))}\n${JSON.stringify(end(1))}`;
    const parser = new NDJSONParser();
    const values: unknown[] = [];
    for (const character of input) values.push(...parser.push(character));
    values.push(...parser.end());
    expect(values).toHaveLength(3);
    expect(values[1]).toMatchObject({ message_type: "event.v1" });
  });
});

describe("TaskStreamCursor", () => {
  it("advances only after UI commit, deduplicates replay and ends at the committed cursor", () => {
    const cursor = new TaskStreamCursor("task-1");
    cursor.begin(0);
    expect(cursor.accept(ready(0)).type).toBe("ready");
    expect(cursor.accept(eventMessage(1)).type).toBe("event");
    expect(cursor.resumeAfter).toBe(0);
    expect(cursor.accept(eventMessage(1)).type).toBe("duplicate");
    const first = (cursor.accept(eventMessage(1)) as { event: TaskEvent }).event;
    cursor.commit(first);
    expect(cursor.resumeAfter).toBe(1);
    const second = (cursor.accept(eventMessage(2)) as { event: TaskEvent }).event;
    cursor.commit(second);
    expect(cursor.accept(end(2))).toEqual({ type: "end", latestStreamSeq: 2 });
  });

  it("rejects a second uncommitted event, gaps and premature end", () => {
    const cursor = new TaskStreamCursor("task-1");
    cursor.begin(0);
    cursor.accept(ready(0));
    const first = (cursor.accept(eventMessage(1)) as { event: TaskEvent }).event;
    expect(() => cursor.accept(eventMessage(2))).toThrow("before the UI commits");
    expect(cursor.resumeAfter).toBe(0);
    expect(() => cursor.accept(end(1))).toThrow("committed cursor");
    cursor.commit(first);
    expect(() => cursor.accept(eventMessage(4))).toThrow("Non-contiguous");
    expect(cursor.resumeAfter).toBe(1);
  });

  it("reopens from the committed cursor after stream errors", () => {
    const cursor = new TaskStreamCursor("task-1");
    cursor.begin(0);
    cursor.accept(ready(0));
    cursor.commit((cursor.accept(eventMessage(1)) as { event: TaskEvent }).event);
    expect(cursor.accept({
      protocol_version: "1.0", message_type: "stream.error.v1", task_id: "task-1", subscription_id: "subscription",
      code: "watch_closed", message: "reconnect", resume_from_stream_seq: 1,
    })).toEqual({ type: "retry", message: "reconnect" });
    cursor.begin(1);
    expect(cursor.accept(ready(1, 1, "new-subscription")).type).toBe("ready");
    expect(cursor.accept(eventMessage(1, "new-subscription")).type).toBe("duplicate");
    expect(cursor.accept(eventMessage(2, "new-subscription")).type).toBe("event");
  });
});

class MockDataChannel {
  onopen?: () => void;
  onclose?: () => void;
  onerror?: () => void;
  onmessage?: (event: MessageEvent<string>) => void;
  readonly sent: string[] = [];
  open() { this.onopen?.(); }
  close() { this.onclose?.(); }
  send(message: string) { this.sent.push(message); }
  emit(message: StreamMessage) { this.onmessage?.({ data: JSON.stringify(message) } as MessageEvent<string>); }
}

class MockPeerConnection {
  static instances: MockPeerConnection[] = [];
  readonly channel = new MockDataChannel();
  onicecandidate?: (event: { candidate: RTCIceCandidate | null }) => void;
  onconnectionstatechange?: () => void;
  connectionState = "new";
  remoteDescription?: RTCSessionDescriptionInit;
  constructor() { MockPeerConnection.instances.push(this); }
  createDataChannel() { return this.channel as unknown as RTCDataChannel; }
  async createOffer() { return { type: "offer", sdp: "mock offer" } as RTCSessionDescriptionInit; }
  async setLocalDescription() {}
  async setRemoteDescription(description: RTCSessionDescriptionInit) { this.remoteDescription = description; }
  async addIceCandidate() {}
  close() { this.connectionState = "closed"; this.onconnectionstatechange?.(); }
}

class MockWorker {
  onmessage?: (event: MessageEvent<WorkerSignalingMessage>) => void;
  onerror?: (event: ErrorEvent) => void;
  readonly posted: MainSignalingMessage[] = [];
  terminated = false;
  watchID = "";
  constructor(readonly attemptID: number) {}
  postMessage(message: MainSignalingMessage) { if (message.type === "start") this.watchID = message.watchID; this.posted.push(message); }
  terminate() { this.terminated = true; }
  emit(message: WorkerSignalingMessage) { this.onmessage?.({ data: message } as MessageEvent<WorkerSignalingMessage>); }
}

const flush = () => new Promise<void>((resolve) => setTimeout(resolve, 0));

afterEach(() => {
  MockPeerConnection.instances = [];
  vi.unstubAllGlobals();
});

describe("watchTaskEvents over WebRTC", () => {
  it("reconnects from the committed cursor and sends DataChannel ACKs", async () => {
    vi.stubGlobal("RTCPeerConnection", MockPeerConnection);
    const workers: MockWorker[] = [];
    const events: number[] = [];
    const states: string[] = [];
    const transports: string[] = [];
    const watching = watchTaskEvents("task-1", {
      onEvent: (event) => events.push(event.stream_seq),
      onConnection: (state) => states.push(state),
      onTransport: (transport) => transports.push(transport),
    }, {
      signal: new AbortController().signal,
      workerFactory: () => {
        const worker = new MockWorker(workers.length + 1);
        workers.push(worker);
        return worker as unknown as Worker;
      },
      webTransportURL: "https://hub.example/api/wt",
      webSocketURL: "wss://hub.example/api/ws",
      retryDelay: async () => {},
    });
    await vi.waitFor(() => { if (workers.length !== 1 || !workers[0].posted.some((message) => message.type === "start")) throw new Error("offer not created"); });
    const first = workers[0];
    const firstStart = first.posted.find((message) => message.type === "start");
    if (!firstStart || firstStart.type !== "start") throw new Error("missing offer");
    expect(firstStart.afterStreamSeq).toBe(0);
    first.emit({ type: "transport", watchID: first.watchID, attemptID: 1, transport: "webtransport" });
    first.emit({ type: "signal", watchID: first.watchID, attemptID: 1, payload: { task_answer: { protocol_version: "1.0", session_id: firstStart.sessionID, description: { type: "answer", sdp: "answer" } } } });
    await flush();
    const firstPeer = MockPeerConnection.instances[0];
    firstPeer.channel.open();
    firstPeer.channel.emit(ready(0, 0, firstStart.sessionID));
    await flush();
    firstPeer.channel.emit(eventMessage(1, firstStart.sessionID));
    await flush();
    expect(firstPeer.channel.sent.map((message) => JSON.parse(message).message_type)).toContain("stream.ack.v1");
    firstPeer.channel.close();
    await vi.waitFor(() => { if (workers.length !== 2 || !workers[1].posted.some((message) => message.type === "start")) throw new Error("second offer not created"); });
    const second = workers[1];
    const secondStart = second.posted.find((message) => message.type === "start");
    if (!secondStart || secondStart.type !== "start") throw new Error("missing second offer");
    expect(secondStart.afterStreamSeq).toBe(1);
    second.emit({ type: "signal", watchID: first.watchID, attemptID: 2, payload: { task_answer: { protocol_version: "1.0", session_id: secondStart.sessionID, description: { type: "answer", sdp: "answer" } } } });
    await flush();
    const secondPeer = MockPeerConnection.instances[1];
    secondPeer.channel.open();
    secondPeer.channel.emit(ready(1, 2, secondStart.sessionID));
    await flush();
    secondPeer.channel.emit(eventMessage(2, secondStart.sessionID));
    await flush();
    secondPeer.channel.emit(end(2, secondStart.sessionID));
    await watching;
    expect(events).toEqual([1, 2]);
    expect(states).toContain("reconnecting");
    expect(states.at(-1)).toBe("ended");
    expect(transports).toEqual(["webtransport"]);
  });
});
