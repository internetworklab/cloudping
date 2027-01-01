import { afterEach, describe, expect, it, vi } from "vitest";
import { NDJSONParser } from "../ndjson";
import { TaskStreamCursor, watchTaskEvents } from "../task-stream";
import type { MainSignalingMessage, TaskCandidateSignal, WorkerSignalingMessage } from "../task-signaling";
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
  onicecandidate?: (event: { candidate: RTCIceCandidate | null | undefined }) => void;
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
  vi.restoreAllMocks();
});

describe("watchTaskEvents over WebRTC", () => {
  it("reconnects from the committed cursor and sends DataChannel ACKs", async () => {
    vi.stubGlobal("RTCPeerConnection", MockPeerConnection);
    const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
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
    // The UI only shows a Reconnecting pill, so the reason is logged once, without SDP or tokens.
    expect(warn).toHaveBeenCalledTimes(1);
    const [line] = warn.mock.calls[0] as [string];
    expect(line).toContain("task-1");
    expect(line).toContain("after event 1");
    expect(line).toContain("Task DataChannel closed before stream.end.v1");
    expect(line).not.toMatch(/sdp|mock offer|token/i);
  });
});

type CandidateMessage = Extract<MainSignalingMessage, { type: "candidate" }>;

function localCandidate(candidate: string): RTCIceCandidate {
  return { toJSON: () => ({ candidate, sdpMid: "0", sdpMLineIndex: 0 }) } as unknown as RTCIceCandidate;
}

async function startWatch() {
  vi.stubGlobal("RTCPeerConnection", MockPeerConnection);
  const workers: MockWorker[] = [];
  const watching = watchTaskEvents("task-1", { onEvent: () => {}, onConnection: () => {} }, {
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
  await vi.waitFor(() => {
    if (workers.length !== 1 || !workers[0].posted.some((message) => message.type === "start")) throw new Error("offer not created");
  });
  const worker = workers[0];
  const start = worker.posted.find((message) => message.type === "start");
  if (!start || start.type !== "start") throw new Error("missing offer");
  return { worker, start, peer: MockPeerConnection.instances[0], watching };
}

function answer(worker: MockWorker, sessionID: string) {
  worker.emit({
    type: "signal", watchID: worker.watchID, attemptID: worker.attemptID,
    payload: { task_answer: { protocol_version: "1.0", session_id: sessionID, description: { type: "answer", sdp: "answer" } } },
  });
}

function remoteCandidate(worker: MockWorker, sessionID: string, candidate: Record<string, unknown>, end = false) {
  worker.emit({
    type: "signal", watchID: worker.watchID, attemptID: worker.attemptID,
    payload: { task_candidate: { protocol_version: "1.0", session_id: sessionID, candidate, end_of_candidates: end } },
  });
}

function sentCandidates(worker: MockWorker): TaskCandidateSignal[] {
  return worker.posted
    .filter((message): message is CandidateMessage => message.type === "candidate")
    .map((message) => message.candidate);
}

async function finish(peer: MockPeerConnection, sessionID: string, watching: Promise<void>) {
  peer.channel.open();
  peer.channel.emit(ready(0, 0, sessionID));
  await flush();
  peer.channel.emit(end(0, sessionID));
  await watching;
}

describe("local ICE candidates", () => {
  const host = "candidate:1 1 UDP 2122252543 192.0.2.1 54321 typ host";
  const eoc: TaskCandidateSignal = { protocol_version: "1.0", session_id: "", candidate: null, end_of_candidates: true };

  it("sends one end-of-candidates for Firefox's empty candidate followed by null", async () => {
    const { worker, start, peer, watching } = await startWatch();
    // Firefox order, all before the Hub answer: a real candidate, a candidate
    // object with an empty string, then the null end-of-candidates event.
    peer.onicecandidate?.({ candidate: localCandidate(host) });
    peer.onicecandidate?.({ candidate: localCandidate("") });
    peer.onicecandidate?.({ candidate: null });
    expect(sentCandidates(worker)).toEqual([]);

    answer(worker, start.sessionID);
    await flush();
    expect(sentCandidates(worker)).toEqual([
      { protocol_version: "1.0", session_id: start.sessionID, candidate: { candidate: host, sdpMid: "0", sdpMLineIndex: 0 } },
      { ...eoc, session_id: start.sessionID },
    ]);
    // Later empty forms are not sent again.
    peer.onicecandidate?.({ candidate: null });
    peer.onicecandidate?.({ candidate: localCandidate("") });
    expect(sentCandidates(worker)).toHaveLength(2);

    // Signaling closes only after the Hub's own end-of-candidates.
    expect(worker.posted.some((message) => message.type === "close")).toBe(false);
    remoteCandidate(worker, start.sessionID, { candidate: "candidate:2 1 UDP 2122252543 198.51.100.1 54321 typ host", sdpMid: "0", sdpMLineIndex: 0 });
    remoteCandidate(worker, start.sessionID, {}, true);
    await flush();
    expect(worker.posted.filter((message) => message.type === "close")).toHaveLength(1);

    await finish(peer, start.sessionID, watching);
  });

  it("treats null, undefined and blank candidates as end-of-candidates", async () => {
    for (const empty of [null, undefined, localCandidate(""), localCandidate("   ")]) {
      MockPeerConnection.instances = [];
      const { worker, start, peer, watching } = await startWatch();
      answer(worker, start.sessionID);
      await flush();
      peer.onicecandidate?.({ candidate: empty });
      expect(sentCandidates(worker)).toEqual([{ ...eoc, session_id: start.sessionID }]);
      // Whichever other empty form follows, there is still exactly one.
      peer.onicecandidate?.({ candidate: empty === null ? undefined : null });
      expect(sentCandidates(worker)).toHaveLength(1);
      await finish(peer, start.sessionID, watching);
    }
  });
});
