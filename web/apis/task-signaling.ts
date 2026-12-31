export type SignalingTransport = "webtransport" | "websocket";
export type SignalingPayload = Record<string, unknown>;

export interface SignalingConnector {
  readonly kind: SignalingTransport;
  send(payload: SignalingPayload): Promise<void>;
  close(): Promise<void>;
}

export interface ConnectorHandlers {
  onMessage(payload: SignalingPayload): void;
  onClose(reason?: unknown): void;
}

export interface ConnectSignalingOptions {
  webTransportOptions?: WebTransportOptions;
  WebTransportImpl?: typeof WebTransport;
  WebSocketImpl?: typeof WebSocket;
}

export interface TaskCandidateSignal {
  protocol_version: string;
  session_id: string;
  candidate: RTCIceCandidateInit | null;
  end_of_candidates?: boolean;
}

export interface StartSignalingMessage {
  type: "start";
  watchID: string;
  attemptID: number;
  taskID: string;
  afterStreamSeq: number;
  sessionID: string;
  description: RTCSessionDescriptionInit;
  webTransportURL: string;
  webSocketURL: string;
  webTransportOptions?: WebTransportOptions;
}

export type MainSignalingMessage =
  | StartSignalingMessage
  | { type: "candidate"; watchID: string; attemptID: number; candidate: TaskCandidateSignal }
  | { type: "close"; watchID: string; attemptID: number };

export type WorkerSignalingMessage =
  | { type: "transport"; watchID: string; attemptID: number; transport: SignalingTransport }
  | { type: "signal"; watchID: string; attemptID: number; payload: SignalingPayload }
  | { type: "error"; watchID: string; attemptID: number; message: string }
  | { type: "closed"; watchID: string; attemptID: number; reason?: string };

export async function fetchTaskSignalingTicket(): Promise<string> {
  const ticketURL = new URL("/api/login/wt-ticket", globalThis.location.origin).toString();
  const response = await fetch(ticketURL, {
    method: "POST", credentials: "same-origin", cache: "no-store",
  });
  if (!response.ok) throw new Error(`Task signaling ticket request failed with HTTP ${response.status}`);
  const body = await response.json() as { token?: string };
  if (!body.token) throw new Error("Task signaling ticket response is missing token");
  return body.token;
}

function closeOnce(handlers: ConnectorHandlers): (reason?: unknown) => void {
  let closed = false;
  return (reason) => {
    if (closed) return;
    closed = true;
    handlers.onClose(reason);
  };
}

async function connectWebSocket(url: string, handlers: ConnectorHandlers, options: ConnectSignalingOptions): Promise<SignalingConnector> {
  const Constructor = options.WebSocketImpl ?? WebSocket;
  const socket = new Constructor(url);
  const finish = closeOnce(handlers);
  await new Promise<void>((resolve, reject) => {
    socket.onopen = () => resolve();
    socket.onerror = (event) => { finish(event); reject(new Error("WebSocket signaling connection failed")); };
    socket.onclose = (event) => finish(event);
  });
  socket.onmessage = (event) => {
    try { handlers.onMessage(JSON.parse(String(event.data)) as SignalingPayload); }
    catch (error) { finish(error); socket.close(); }
  };
  return {
    kind: "websocket",
    async send(payload) { socket.send(JSON.stringify(payload)); },
    async close() { socket.close(1000, "Task signaling complete"); finish(); },
  };
}

async function connectWebTransport(url: string, handlers: ConnectorHandlers, options: ConnectSignalingOptions): Promise<SignalingConnector> {
  const Constructor = options.WebTransportImpl ?? WebTransport;
  const session = new Constructor(url, options.webTransportOptions);
  const finish = closeOnce(handlers);
  session.closed.then(finish).catch(finish);
  await session.ready;
  const stream = await session.createBidirectionalStream();
  const writer = stream.writable.getWriter();
  const reader = stream.readable.getReader();
  const decoder = new TextDecoder();
  const encoder = new TextEncoder();
  void (async () => {
    let buffer = "";
    try {
      while (true) {
        const { done, value } = await reader.read();
        if (done) break;
        buffer += decoder.decode(value, { stream: true });
        let newline = buffer.indexOf("\n");
        while (newline >= 0) {
          const line = buffer.slice(0, newline);
          buffer = buffer.slice(newline + 1);
          if (line.trim()) handlers.onMessage(JSON.parse(line) as SignalingPayload);
          newline = buffer.indexOf("\n");
        }
      }
      buffer += decoder.decode();
      if (buffer.trim()) handlers.onMessage(JSON.parse(buffer) as SignalingPayload);
      finish();
    } catch (error) { finish(error); }
  })();
  return {
    kind: "webtransport",
    async send(payload) { await writer.write(encoder.encode(JSON.stringify(payload) + "\n")); },
    async close() {
      try { await writer.close(); } catch { /* the session may already be closed */ }
      session.close();
      finish();
    },
  };
}

/** Transport selection is fully contained here; callers see one connector API. */
export async function connectSignaling(
  webTransportURL: string,
  webSocketURL: string,
  handlers: ConnectorHandlers,
  options: ConnectSignalingOptions = {},
): Promise<SignalingConnector> {
  if (typeof WebTransport !== "undefined" || options.WebTransportImpl) {
    try { return await connectWebTransport(webTransportURL, handlers, options); }
    catch { /* fall through before any offer is sent */ }
  }
  return connectWebSocket(webSocketURL, handlers, options);
}
