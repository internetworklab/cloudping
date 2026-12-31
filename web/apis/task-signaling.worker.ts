/// <reference lib="webworker" />
import { connectSignaling, fetchTaskSignalingTicket, type MainSignalingMessage, type SignalingConnector, type SignalingPayload, type WorkerSignalingMessage } from "./task-signaling";

const scope = self as unknown as DedicatedWorkerGlobalScope;
let active: { watchID: string; attemptID: number; connector: SignalingConnector } | undefined;

function post(message: WorkerSignalingMessage) { scope.postMessage(message); }

async function closeActive() {
  const previous = active;
  active = undefined;
  if (previous) await previous.connector.close().catch(() => {});
}

scope.onmessage = (event: MessageEvent<MainSignalingMessage>) => {
  const message = event.data;
  void (async () => {
    if (message.type === "close") {
      if (active?.watchID === message.watchID && active.attemptID === message.attemptID) await closeActive();
      return;
    }
    if (message.type === "candidate") {
      if (active?.watchID === message.watchID && active.attemptID === message.attemptID) {
        await active.connector.send({ task_candidate: message.candidate });
      }
      return;
    }
    await closeActive();
    try {
      const token = await fetchTaskSignalingTicket();
      const connector = await connectSignaling(message.webTransportURL, message.webSocketURL, {
        onMessage(payload: SignalingPayload) {
          if (active?.watchID === message.watchID && active.attemptID === message.attemptID) {
            post({ type: "signal", watchID: message.watchID, attemptID: message.attemptID, payload });
          }
        },
        onClose(reason) {
          if (active?.watchID === message.watchID && active.attemptID === message.attemptID) {
            post({ type: "closed", watchID: message.watchID, attemptID: message.attemptID, reason: reason instanceof Error ? reason.message : String(reason ?? "") });
          }
        },
      }, { webTransportOptions: message.webTransportOptions });
      active = { watchID: message.watchID, attemptID: message.attemptID, connector };
      post({ type: "transport", watchID: message.watchID, attemptID: message.attemptID, transport: connector.kind });
      await connector.send({ task_offer: {
        task_id: message.taskID,
        after_stream_seq: message.afterStreamSeq,
        session_id: message.sessionID,
        description: message.description,
        token,
      } });
    } catch (error) {
      await closeActive();
      post({ type: "error", watchID: message.watchID, attemptID: message.attemptID, message: error instanceof Error ? error.message : String(error) });
    }
  })();
};

export {};
