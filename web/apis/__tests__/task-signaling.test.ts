import { afterEach, describe, expect, it, vi } from "vitest";
import { connectSignaling, fetchTaskSignalingTicket, type SignalingPayload } from "../task-signaling";

afterEach(() => vi.unstubAllGlobals());

class FakeWebSocket {
  static instances: FakeWebSocket[] = [];
  onopen?: () => void;
  onerror?: () => void;
  onclose?: () => void;
  onmessage?: (event: { data: string }) => void;
  readonly sent: string[] = [];
  constructor(readonly url: string) {
    FakeWebSocket.instances.push(this);
    queueMicrotask(() => this.onopen?.());
  }
  send(value: string) { this.sent.push(value); }
  close() { this.onclose?.(); }
}

class FailingWebTransport { constructor() { throw new Error("WT unavailable"); } }

describe("transparent signaling connectors", () => {
  it("resolves the ticket URL against the Worker origin", async () => {
    vi.stubGlobal("location", { origin: "https://hub.example" });
    const fetchMock = vi.fn().mockResolvedValue(new Response(JSON.stringify({ token: "ticket" }), { status: 200 }));
    vi.stubGlobal("fetch", fetchMock);

    await expect(fetchTaskSignalingTicket()).resolves.toBe("ticket");
    expect(fetchMock).toHaveBeenCalledWith("https://hub.example/api/login/wt-ticket", {
      method: "POST", credentials: "same-origin", cache: "no-store",
    });
  });

  it("uses WebTransport first and falls back to WebSocket before sending an offer", async () => {
    FakeWebSocket.instances = [];
    const connector = await connectSignaling("https://hub.example/api/wt", "wss://hub.example/api/ws", { onMessage: () => {}, onClose: () => {} }, {
      WebTransportImpl: FailingWebTransport as unknown as typeof WebTransport,
      WebSocketImpl: FakeWebSocket as unknown as typeof WebSocket,
    });
    expect(connector.kind).toBe("websocket");
    expect(FakeWebSocket.instances).toHaveLength(1);
    expect(FakeWebSocket.instances[0].url).toBe("wss://hub.example/api/ws");
    await connector.send({ task_offer: { task_id: "task-1" } });
    expect(JSON.parse(FakeWebSocket.instances[0].sent[0])).toEqual({ task_offer: { task_id: "task-1" } });
  });

  it("keeps WebTransport framing and transport selection inside the connector", async () => {
    const writes: Uint8Array[] = [];
    const payloads: SignalingPayload[] = [];
    const chunks = [

      new TextEncoder().encode('{"task_answer":{"protocol_version":"1.0"}}\n{"task_candidate":{"protocol_version":"1.0"}}\n'),

    ];
    let index = 0;
    const reader = { read: async () => index < chunks.length ? { done: false, value: chunks[index++] } : { done: true, value: undefined } };
    const writer = { write: async (value: Uint8Array) => { writes.push(value); }, close: async () => {} };
    class FakeWebTransport {
      readonly ready = Promise.resolve();
      readonly closed = new Promise(() => {});
      async createBidirectionalStream() {
        return { readable: { getReader: () => reader }, writable: { getWriter: () => writer } };
      }
      close() {}
    }
    const connector = await connectSignaling("https://hub.example/api/wt", "wss://hub.example/api/ws", { onMessage: (payload) => payloads.push(payload), onClose: () => {} }, {
      WebTransportImpl: FakeWebTransport as unknown as typeof WebTransport,
      WebSocketImpl: FakeWebSocket as unknown as typeof WebSocket,
    });
    expect(connector.kind).toBe("webtransport");
    await connector.send({ task_offer: { task_id: "task-1" } });
    expect(new TextDecoder().decode(writes[0])).toBe('{"task_offer":{"task_id":"task-1"}}\n');
    await new Promise<void>((resolve) => setTimeout(resolve, 0));
    expect(payloads).toEqual([{ task_answer: { protocol_version: "1.0" } }, { task_candidate: { protocol_version: "1.0" } }]);
  });
});
