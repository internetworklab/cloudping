import { useEffect, useState } from "react";
import { watchTaskEvents, type StreamConnectionState } from "./task-stream";
import type { TaskEvent } from "./task-types";
import type { SignalingTransport } from "./task-signaling";

// Optional public hashes are only for short-lived local self-signed certificates.
// Production continues to use the browser/system trust store.
const webTransportOptions = process.env.NEXT_PUBLIC_WEBTRANSPORT_CERTIFICATE_HASHES
  ? {
      serverCertificateHashes: (JSON.parse(process.env.NEXT_PUBLIC_WEBTRANSPORT_CERTIFICATE_HASHES) as { algorithm: string; value: string }[]).map((hash) => ({
        algorithm: hash.algorithm,
        value: Uint8Array.from(atob(hash.value), (character) => character.charCodeAt(0)).buffer,
      })),
    } as WebTransportOptions
  : undefined;

export function useTaskEvents(taskID: string) {
  const [events, setEvents] = useState<TaskEvent[]>([]);
  const [connection, setConnection] = useState<StreamConnectionState>("connecting");
  const [cursor, setCursor] = useState(0);
  const [streamError, setStreamError] = useState<string>();
  const [transport, setTransport] = useState<SignalingTransport>();

  useEffect(() => {
    const controller = new AbortController();
    void watchTaskEvents(taskID, {
      onConnection(state, nextCursor, message) {
        setConnection(state);
        setCursor(nextCursor);
        setStreamError(message);
      },
      onEvent(event) {
        setCursor(event.stream_seq);
        setEvents((current) => {
          const existing = current.find((item) => item.stream_seq === event.stream_seq);
          if (existing?.event_id === event.event_id) return current;
          return [...current.filter((item) => item.stream_seq !== event.stream_seq), event]
            .sort((a, b) => a.stream_seq - b.stream_seq);
        });
      },
      onTransport: setTransport,
    }, { signal: controller.signal, webTransportOptions }).catch((error: unknown) => {
      if (!controller.signal.aborted) {
        setConnection("error");
        setStreamError(error instanceof Error ? error.message : String(error));
      }
    });
    // Abort only this viewer. The server-side Task continues running.
    return () => controller.abort();
  }, [taskID]);

  return { events, connection, cursor, streamError, transport };
}
