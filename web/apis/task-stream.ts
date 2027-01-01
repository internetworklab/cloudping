import type { MainSignalingMessage, SignalingTransport, TaskCandidateSignal, WorkerSignalingMessage } from "./task-signaling";
import type { StreamMessage, TaskEvent } from "./task-types";

export type StreamConnectionState = "connecting" | "ready" | "reconnecting" | "ended" | "error";
export type StreamAction =
  | { type: "ready"; latestStreamSeq: number }
  | { type: "event"; event: TaskEvent }
  | { type: "duplicate"; event: TaskEvent }
  | { type: "heartbeat"; latestStreamSeq: number }
  | { type: "retry"; message: string }
  | { type: "end"; latestStreamSeq: number };

export class StreamProtocolError extends Error {
  constructor(message: string) { super(message); this.name = "StreamProtocolError"; }
}

class TaskFatalError extends Error {
  constructor(message: string) { super(message); this.name = "TaskFatalError"; }
}

function nonNegative(value: number | undefined, field: string): number {
  if (value === undefined || !Number.isSafeInteger(value) || value < 0) {
    throw new StreamProtocolError(`${field} must be a non-negative integer`);
  }
  return value;
}

/** Tracks delivered events separately from the cursor committed by the UI. */
export class TaskStreamCursor {
  private committed = 0;
  private next = 1;
  private pending?: TaskEvent;
  private eventIDs = new Map<number, string>();
  private connection?: { after: number; ready: boolean; subscriptionID: string };

  constructor(private readonly taskID: string) {}
  get resumeAfter(): number { return this.committed; }

  begin(after = this.committed): void {
    if (after !== this.committed) {
      throw new StreamProtocolError(`Cannot skip committed events: cursor=${this.committed}, requested=${after}`);
    }
    this.connection = { after, ready: false, subscriptionID: "" };
    this.next = after + 1;
    this.pending = undefined;
  }

  accept(input: unknown): StreamAction {
    if (!this.connection) throw new StreamProtocolError("Stream connection has not been started");
    if (!input || typeof input !== "object") throw new StreamProtocolError("Stream message must be an object");
    const message = input as StreamMessage;
    if (message.protocol_version !== "1.0") throw new StreamProtocolError("Unsupported stream protocol version");
    if (message.task_id !== this.taskID) throw new StreamProtocolError("Stream message belongs to a different task");
    if (!message.subscription_id) throw new StreamProtocolError("Stream subscription_id is required");
    if (message.message_type === "stream.ready.v1") return this.acceptReady(message);
    const connection = this.connection;
    if (!connection.ready) throw new StreamProtocolError("stream.ready.v1 must precede events and control messages");
    if (message.subscription_id !== connection.subscriptionID) {
      throw new StreamProtocolError("Stream subscription changed without a reconnect");
    }
    switch (message.message_type) {
      case "event.v1": return this.acceptEvent(message.event);
      case "stream.heartbeat.v1": {
        const latest = nonNegative(message.latest_stream_seq, "latest_stream_seq");
        if (!message.server_time || latest < this.committed) throw new StreamProtocolError("Heartbeat cursor is invalid");
        return { type: "heartbeat", latestStreamSeq: latest };
      }
      case "stream.error.v1": {
        nonNegative(message.resume_from_stream_seq, "resume_from_stream_seq");
        if (!message.code) throw new StreamProtocolError("Stream error code is required");
        return { type: "retry", message: message.message || `Stream error: ${message.code}` };
      }
      case "stream.end.v1": {
        const latest = nonNegative(message.latest_stream_seq, "latest_stream_seq");
        if (latest !== this.committed) {
          throw new StreamProtocolError(`Stream ended at ${latest}, but the committed cursor is ${this.committed}`);
        }
        return { type: "end", latestStreamSeq: latest };
      }
      default: throw new StreamProtocolError(`Unsupported stream message: ${message.message_type}`);
    }
  }

  private acceptReady(message: StreamMessage): StreamAction {
    const connection = this.connection!;
    if (connection.ready) throw new StreamProtocolError("Duplicate stream.ready.v1");
    const requested = nonNegative(message.requested_after_stream_seq, "requested_after_stream_seq");
    const next = nonNegative(message.next_stream_seq, "next_stream_seq");
    const latest = nonNegative(message.latest_stream_seq, "latest_stream_seq");
    if (requested !== connection.after || next !== requested + 1 || latest < requested ||
        message.history_complete !== true || !message.keyframe_url) {
      throw new StreamProtocolError("Ready cursors or history metadata are inconsistent");
    }
    connection.ready = true;
    connection.subscriptionID = message.subscription_id;
    return { type: "ready", latestStreamSeq: latest };
  }

  private acceptEvent(event: TaskEvent | undefined): StreamAction {
    if (!event || event.task_id !== this.taskID || event.schema_version !== "1.0" || !event.event_id) {
      throw new StreamProtocolError("Event identity or task is invalid");
    }
    if (!Number.isSafeInteger(event.stream_seq) || event.stream_seq < 1) {
      throw new StreamProtocolError("Event stream_seq must be a positive integer");
    }
    const previousID = this.eventIDs.get(event.stream_seq);
    if (previousID !== undefined) {
      if (previousID !== event.event_id) throw new StreamProtocolError("Event ID conflicts with an accepted sequence");
      return { type: "duplicate", event };
    }
    if (this.pending) throw new StreamProtocolError("Cannot accept another event before the UI commits the previous event");
    if (event.stream_seq !== this.next) {
      throw new StreamProtocolError(`Non-contiguous event sequence: got ${event.stream_seq}, want ${this.next}`);
    }
    for (const [sequence, id] of this.eventIDs) {
      if (id === event.event_id) throw new StreamProtocolError(`Event ID ${id} was already accepted at sequence ${sequence}`);
    }
    this.eventIDs.set(event.stream_seq, event.event_id);
    this.next = event.stream_seq + 1;
    this.pending = event;
    return { type: "event", event };
  }

  commit(event: TaskEvent): string {
    if (!this.pending || this.pending.event_id !== event.event_id || this.pending.stream_seq !== event.stream_seq) {
      throw new StreamProtocolError("Cannot commit an event that is not currently pending");
    }
    this.pending = undefined;
    this.committed = event.stream_seq;
    return this.connection!.subscriptionID;
  }
}

export interface TaskStreamCallbacks {
  onConnection(state: StreamConnectionState, cursor: number, message?: string): void;
  onEvent(event: TaskEvent): void;
  onTransport?(transport: SignalingTransport): void;
}

export interface WatchTaskOptions {
  signal: AbortSignal;
  workerFactory?: () => Worker;
  webTransportURL?: string;
  webSocketURL?: string;
  webTransportOptions?: WebTransportOptions;
  signalingTimeoutMS?: number;
  retryDelay?: (attempt: number) => Promise<void>;
}

function abortableDelay(signal: AbortSignal, attempt: number): Promise<void> {
  const milliseconds = Math.min(15_000, 500 * 2 ** Math.min(attempt, 5));
  return new Promise((resolve) => {
    if (signal.aborted) return resolve();
    const timer = setTimeout(resolve, milliseconds);
    signal.addEventListener("abort", () => { clearTimeout(timer); resolve(); }, { once: true });
  });
}

class Deferred<T> {
  readonly promise: Promise<T>;
  resolve!: (value: T | PromiseLike<T>) => void;
  reject!: (reason?: unknown) => void;
  settled = false;
  constructor() { this.promise = new Promise<T>((resolve, reject) => { this.resolve = resolve; this.reject = reject; }); }
}

async function withDeadline<T>(promise: Promise<T>, milliseconds: number, message: string): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    return await Promise.race([promise, new Promise<T>((_, reject) => {
      timer = setTimeout(() => reject(new Error(message)), milliseconds);
    })]);
  } finally { if (timer !== undefined) clearTimeout(timer); }
}

class RTCAttempt {
  private peer?: RTCPeerConnection;
  private channel?: RTCDataChannel;
  private worker?: Worker;
  private readonly done = new Deferred<void>();
  private readonly opened = new Deferred<void>();
  private answerSet = false;
  private localCandidates: TaskCandidateSignal[] = [];
  private remoteCandidates: TaskCandidateSignal[] = [];
  private localEOC = false;
  private remoteEOC = false;
  private signalingComplete = false;
  private streamQueue: Promise<void> = Promise.resolve();
  private signalQueue: Promise<void> = Promise.resolve();
  private ended = false;
  private closed = false;

  constructor(
    private readonly watchID: string,
    private readonly attemptID: number,
    private readonly sessionID: string,
    private readonly taskID: string,
    private readonly cursor: TaskStreamCursor,
    private readonly callbacks: TaskStreamCallbacks,
    private readonly options: WatchTaskOptions,
  ) {}

  async run(): Promise<void> {
    const factory = this.options.workerFactory ?? (() => new Worker(new URL("./task-signaling.worker.ts", import.meta.url), { type: "module" }));
    this.worker = factory();
    this.worker.onmessage = (event: MessageEvent<WorkerSignalingMessage>) => {
      const message = event.data;
      if (message.watchID !== this.watchID || message.attemptID !== this.attemptID) return;
      if (message.type === "transport") { this.callbacks.onTransport?.(message.transport); return; }
      if (message.type === "error") { this.fail(new Error(message.message)); return; }
      if (message.type === "closed") {
        if (!this.signalingComplete) this.fail(new Error(`Signaling closed before ICE completed: ${message.reason ?? ""}`));
        return;
      }
      this.signalQueue = this.signalQueue.then(() => this.handleSignal(message.payload)).catch((error) => this.fail(error));
    };
    this.worker.onerror = (event) => this.fail(new Error(event.message || "Task signaling worker failed"));

    this.peer = new RTCPeerConnection({});
    this.peer.onicecandidate = (event) => this.handleLocalCandidate(event.candidate);
    this.peer.onconnectionstatechange = () => {
      if (this.peer?.connectionState === "failed") this.fail(new Error("WebRTC connection failed"));
    };
    this.channel = this.peer.createDataChannel("cloudping.task-events.v1");
    this.channel.onopen = () => this.opened.resolve();
    this.channel.onerror = () => this.fail(new Error("Task DataChannel failed"));
    this.channel.onclose = () => { if (!this.ended) this.fail(new Error("Task DataChannel closed before stream.end.v1")); };
    this.channel.onmessage = (event) => {
      this.streamQueue = this.streamQueue.then(() => this.handleStreamMessage(event)).catch((error) => this.fail(error));
    };

    const description = await this.peer.createOffer();
    await this.peer.setLocalDescription(description);
    const start: MainSignalingMessage = {
      type: "start", watchID: this.watchID, attemptID: this.attemptID,
      taskID: this.taskID, afterStreamSeq: this.cursor.resumeAfter, sessionID: this.sessionID,
      description,
      webTransportURL: this.options.webTransportURL ?? new URL("/api/wt", globalThis.location.origin).toString(),
      webSocketURL: this.options.webSocketURL ?? new URL("/api/ws", globalThis.location.origin).toString().replace(/^http:/, "ws:").replace(/^https:/, "wss:"),
      webTransportOptions: this.options.webTransportOptions,
    };
    this.worker.postMessage(start);
    await withDeadline(this.opened.promise, this.options.signalingTimeoutMS ?? 15_000, "Timed out opening Task DataChannel");
    await this.done.promise;
  }

  close() {
    if (this.closed) return;
    this.closed = true;
    try { this.channel?.close(); } catch { /* already closed */ }
    try { this.peer?.close(); } catch { /* already closed */ }
    this.worker?.terminate();
  }

  private fail(error: unknown) {
    if (this.closed || this.done.settled) return;
    this.done.settled = true;
    this.done.reject(error);
    this.close();
  }

  private finish() {
    if (this.done.settled) return;
    this.done.settled = true;
    this.done.resolve();
  }

  private handleLocalCandidate(candidate: RTCIceCandidate | null | undefined) {
    const described = candidate?.toJSON() ?? null;
    // Firefox ends gathering with a candidate object whose candidate string is
    // empty and only then fires the null event; an undefined candidate is the
    // same thing. The Hub rejects an empty candidate, so every empty form means
    // end-of-candidates, and only the first one is sent.
    const end = described === null || !described.candidate?.trim();
    if (end) {
      if (this.localEOC) return;
      this.localEOC = true;
    }
    const signal: TaskCandidateSignal = end
      ? { protocol_version: "1.0", session_id: this.sessionID, candidate: null, end_of_candidates: true }
      : { protocol_version: "1.0", session_id: this.sessionID, candidate: described };
    if (!this.answerSet) { this.localCandidates.push(signal); return; }
    this.worker?.postMessage({ type: "candidate", watchID: this.watchID, attemptID: this.attemptID, candidate: signal } satisfies MainSignalingMessage);
    this.maybeCloseSignaling();
  }

  private async handleSignal(payload: Record<string, unknown>) {
    if (payload.task_error) {
      const detail = payload.task_error as { message?: string; code?: string };
      this.fail(new TaskFatalError(`Hub rejected Task RTC offer (${detail.code ?? "error"}): ${detail.message ?? "unknown error"}`));
      return;
    }
    if (payload.task_answer) {
      if (this.answerSet) throw new StreamProtocolError("Duplicate Task answer");
      const answer = payload.task_answer as { protocol_version?: string; session_id?: string; description?: RTCSessionDescriptionInit };
      if (answer.protocol_version !== "1.0" || answer.session_id !== this.sessionID || answer.description?.type !== "answer") {
        throw new StreamProtocolError("Hub returned an invalid or stale WebRTC answer");
      }
      await this.peer!.setRemoteDescription(answer.description);
      this.answerSet = true;
      for (const candidate of this.remoteCandidates) await this.addRemoteCandidate(candidate);
      this.remoteCandidates = [];
      for (const candidate of this.localCandidates) {
        this.worker?.postMessage({ type: "candidate", watchID: this.watchID, attemptID: this.attemptID, candidate } satisfies MainSignalingMessage);
      }
      this.localCandidates = [];
      this.maybeCloseSignaling();
      return;
    }
    if (payload.task_candidate) {
      const candidate = payload.task_candidate as TaskCandidateSignal;
      if (candidate.protocol_version !== "1.0" || candidate.session_id !== this.sessionID) {
        throw new StreamProtocolError("Received an invalid or stale ICE candidate");
      }
      if (!this.answerSet) { this.remoteCandidates.push(candidate); return; }
      await this.addRemoteCandidate(candidate);
      return;
    }
    throw new StreamProtocolError("Received a non-candidate Task signaling message");
  }

  private async addRemoteCandidate(signal: TaskCandidateSignal) {
    if (signal.end_of_candidates) {
      if (signal.candidate?.candidate) throw new StreamProtocolError("End-of-candidates contains a candidate");
      if (this.remoteEOC) throw new StreamProtocolError("Duplicate end-of-candidates");
      this.remoteEOC = true;
      await this.peer!.addIceCandidate(null);
    } else {
      if (this.remoteEOC) throw new StreamProtocolError("Candidate received after end-of-candidates");
      if (!signal.candidate?.candidate) throw new StreamProtocolError("ICE candidate is empty");
      await this.peer!.addIceCandidate(signal.candidate);
    }
    this.maybeCloseSignaling();
  }

  private maybeCloseSignaling() {
    if (!this.localEOC || !this.remoteEOC || this.signalingComplete) return;
    this.signalingComplete = true;
    this.worker?.postMessage({ type: "close", watchID: this.watchID, attemptID: this.attemptID } satisfies MainSignalingMessage);
  }

  private async handleStreamMessage(event: MessageEvent<string>) {
    const action = this.cursor.accept(JSON.parse(event.data));
    switch (action.type) {
      case "ready":
        this.callbacks.onConnection("ready", this.cursor.resumeAfter);
        break;
      case "event": {
        this.callbacks.onEvent(action.event);
        const subscriptionID = this.cursor.commit(action.event);
        this.channel!.send(JSON.stringify({
          protocol_version: "1.0", message_type: "stream.ack.v1", task_id: this.taskID,
          subscription_id: subscriptionID, acked_stream_seq: action.event.stream_seq,
        }));
        break;
      }
      case "retry": throw new StreamProtocolError(action.message);
      case "end":
        this.ended = true;
        this.callbacks.onConnection("ended", this.cursor.resumeAfter);
        this.finish();
        break;
      default: break;
    }
  }
}

/** Uses WebRTC DataChannel for all Task events; there is no browser NDJSON fallback. */
export async function watchTaskEvents(taskID: string, callbacks: TaskStreamCallbacks, options: WatchTaskOptions): Promise<void> {
  const cursor = new TaskStreamCursor(taskID);
  const watchID = globalThis.crypto.randomUUID();
  const retryDelay = options.retryDelay ?? ((attempt: number) => abortableDelay(options.signal, attempt));
  let attempt = 0;
  while (!options.signal.aborted) {
    const after = cursor.resumeAfter;
    cursor.begin(after);
    const sessionID = globalThis.crypto.randomUUID();
    const attemptID = ++attempt;
    callbacks.onConnection(attemptID === 1 ? "connecting" : "reconnecting", after);
    const rtc = new RTCAttempt(watchID, attemptID, sessionID, taskID, cursor, callbacks, options);
    try {
      await rtc.run();
      return;
    } catch (error) {
      if (options.signal.aborted) return;
      if (error instanceof TaskFatalError) {
        callbacks.onConnection("error", cursor.resumeAfter, error.message);
        return;
      }
      const message = error instanceof Error ? error.message : String(error);
      // The UI only shows a Reconnecting pill; the reason belongs in the console.
      console.warn(`[task-stream] task ${taskID} reconnecting after event ${cursor.resumeAfter} (attempt ${attempt}): ${message}`);
      callbacks.onConnection("reconnecting", cursor.resumeAfter, message);
      await retryDelay(attempt - 1);
    } finally { rtc.close(); }
  }
}
