"use client";

import { useMemo, useState } from "react";
import {
  Alert, Box, Button, Card, CardContent, Chip, CircularProgress, Divider,
  Stack, Table, TableBody, TableCell, TableContainer, TableHead, TableRow,
  Tooltip, Typography,
} from "@mui/material";
import { cancelTask } from "@/apis/task-client";
import { aggregatePingEvents, aggregateTracerouteEvents, type ReplyObservation } from "@/apis/task-results";
import { isTerminalTaskStatus, stateChangeFromEvent, type Task, type TaskStatus } from "@/apis/task-types";
import { useTaskEvents } from "@/apis/useTaskEvents";

function formatRTT(value?: number): string {
  return typeof value === "number" && Number.isFinite(value) ? `${value.toFixed(value < 10 ? 2 : 1)} ms` : "—";
}

function location(reply: ReplyObservation): string {
  const place = [reply.city, reply.region, reply.country_code || reply.country].filter(Boolean).join(", ");
  return place || reply.location || "—";
}

function network(reply: ReplyObservation): string {
  return [reply.asn, reply.isp].filter(Boolean).join(" · ") || "—";
}

function details(reply: ReplyObservation): string {
  return [
    `proto_seq=${reply.protocolSeq}`,
    reply.resolvedIP ? `resolved=${reply.resolvedIP}` : "",
    reply.received_ttl ? `TTL=${reply.received_ttl}` : "",
    reply.size ? `size=${reply.size}` : "",
    reply.last_hop ? "last_hop" : "",
    reply.duplicate ? "duplicate" : "",
    reply.icmp_type !== undefined ? `ICMP ${reply.icmp_type}/${reply.icmp_code ?? "?"}` : "",
    reply.ip_protocol ? `IP proto=${reply.ip_protocol}` : "",
    reply.final ? "final" : "",
  ].filter(Boolean).join(" · ");
}

function statusColor(status: TaskStatus): "default" | "success" | "error" | "warning" | "info" {
  if (status === "completed") return "success";
  if (status === "failed") return "error";
  if (status === "cancelled" || status === "cancelling") return "warning";
  if (status === "running") return "info";
  return "default";
}

function Peer({ reply }: { reply: ReplyObservation }) {
  return (
    <Box>
      <Typography variant="body2" sx={{ overflowWrap: "anywhere" }}>{reply.peer}</Typography>
      {reply.rdns && <Typography variant="caption" color="text.secondary" sx={{ overflowWrap: "anywhere" }}>{reply.rdns}</Typography>}
    </Box>
  );
}

function Outcome({ status, error }: { status: string; error?: { message: string } }) {
  return (
    <Box>
      <Chip size="small" variant="outlined" color={status === "ok" ? "success" : status === "timeout" ? "warning" : "error"} label={status} />
      {error && <Typography variant="caption" color="error" display="block">{error.message}</Typography>}
    </Box>
  );
}

const header = (labels: string[]) => (
  <TableHead><TableRow>{labels.map((label) => <TableCell key={label}>{label}</TableCell>)}</TableRow></TableHead>
);

function PingTable({ task, events }: { task: Task; events: Parameters<typeof aggregatePingEvents>[1] }) {
  const results = useMemo(() => aggregatePingEvents(task, events), [task, events]);
  return (
    <>
      <Stack spacing={0.5} sx={{ mb: 1 }}>
        {results.cells.map((cell) => (
          <Typography variant="caption" color="text.secondary" key={cell.cellKey}>
            {cell.source.node_name} → {cell.target.input}: {cell.receivedSamples}/{cell.samples.length} samples received,
            {` ${cell.lossPercent.toFixed(0)}% loss; min/avg/max ${formatRTT(cell.minRTT)} / ${formatRTT(cell.avgRTT)} / ${formatRTT(cell.maxRTT)}`}
          </Typography>
        ))}
      </Stack>
      {results.issues.map((issue) => <Alert severity="warning" key={issue} sx={{ mb: 1 }}>{issue}</Alert>)}
      <TableContainer sx={{ maxHeight: 560 }}>
        <Table size="small" stickyHeader aria-label="Ping results">
          {header(["Source", "Target", "Sample / observation", "Outcome", "Peer", "RTT", "Network", "Location", "Details"])}
          <TableBody>
            {results.cells.flatMap((cell) => {
              if (cell.samples.length === 0) return [
                <TableRow key={cell.cellKey}>
                  <TableCell>{cell.source.node_name}</TableCell><TableCell>{cell.target.input}</TableCell>
                  <TableCell colSpan={7}>Waiting for probe events…</TableCell>
                </TableRow>,
              ];
              return cell.samples.flatMap((sample) => {
                if (sample.replies.length === 0) return sample.outcomes.map((outcome) => (
                  <TableRow key={`${cell.cellKey}-${sample.sampleSeq}-${outcome.streamSeq}`}>
                    <TableCell>{cell.source.node_name}</TableCell><TableCell>{cell.target.input}</TableCell>
                    <TableCell>{sample.sampleSeq} / {outcome.observationSeq}{outcome.final ? " (final)" : ""}</TableCell>
                    <TableCell><Outcome status={outcome.status} error={outcome.error} /></TableCell>
                    <TableCell colSpan={5}>{outcome.status === "timeout" ? "No reply before packet timeout" : "No reply"}</TableCell>
                  </TableRow>
                ));
                return sample.replies.map((reply, index) => (
                  <TableRow key={`${cell.cellKey}-${reply.streamSeq}-${index}`}>
                    <TableCell>{cell.source.node_name}</TableCell><TableCell>{cell.target.input}</TableCell>
                    <TableCell>{reply.sampleSeq} / {reply.observationSeq}</TableCell>
                    <TableCell><Outcome status={reply.outcome} error={reply.error} /></TableCell>
                    <TableCell><Peer reply={reply} /></TableCell><TableCell>{formatRTT(reply.rttMS)}</TableCell>
                    <TableCell>{network(reply)}</TableCell><TableCell>{location(reply)}</TableCell>
                    <TableCell sx={{ minWidth: 220 }}>{details(reply)}</TableCell>
                  </TableRow>
                ));
              });
            })}
          </TableBody>
        </Table>
      </TableContainer>
    </>
  );
}

function TracerouteTable({ task, events }: { task: Task; events: Parameters<typeof aggregateTracerouteEvents>[1] }) {
  const results = useMemo(() => aggregateTracerouteEvents(task, events), [task, events]);
  return (
    <>
      {results.issues.map((issue) => <Alert severity="warning" key={issue} sx={{ mb: 1 }}>{issue}</Alert>)}
      <TableContainer sx={{ maxHeight: 640 }}>
        <Table size="small" stickyHeader aria-label="Traceroute results">
          {header(["Source", "Target", "Sample", "Hop", "Outcome", "Peer / ECMP reply", "RTT", "Network", "Location", "Details"])}
          <TableBody>
            {results.cells.flatMap((cell) => {
              if (cell.hops.length === 0) return [
                <TableRow key={cell.cellKey}>
                  <TableCell>{cell.source.node_name}</TableCell><TableCell>{cell.target.input}</TableCell>
                  <TableCell colSpan={8}>Waiting for hop events…</TableCell>
                </TableRow>,
              ];
              return cell.hops.flatMap((hop) => hop.samples.flatMap((sample) => {
                if (sample.replies.length === 0) return sample.outcomes.map((outcome) => (
                  <TableRow key={`${cell.cellKey}-${hop.hop}-${sample.sampleSeq}-${outcome.streamSeq}`}>
                    <TableCell>{cell.source.node_name}</TableCell><TableCell>{cell.target.input}</TableCell>
                    <TableCell>{sample.sampleSeq}</TableCell><TableCell>{hop.hop}</TableCell>
                    <TableCell><Outcome status={outcome.status} error={outcome.error} /></TableCell>
                    <TableCell colSpan={5}>{outcome.status === "timeout" ? "* (timeout)" : "No reply"}</TableCell>
                  </TableRow>
                ));
                return sample.replies.map((reply, index) => (
                  <TableRow key={`${cell.cellKey}-${hop.hop}-${reply.streamSeq}-${index}`}>
                    <TableCell>{cell.source.node_name}</TableCell><TableCell>{cell.target.input}</TableCell>
                    <TableCell>{reply.sampleSeq}</TableCell><TableCell>{hop.hop}</TableCell>
                    <TableCell><Outcome status={reply.outcome} error={reply.error} /></TableCell>
                    <TableCell><Peer reply={reply} /></TableCell><TableCell>{formatRTT(reply.rttMS)}</TableCell>
                    <TableCell>{network(reply)}</TableCell><TableCell>{location(reply)}</TableCell>
                    <TableCell sx={{ minWidth: 220 }}>{details(reply)}</TableCell>
                  </TableRow>
                ));
              }));
            })}
          </TableBody>
        </Table>
      </TableContainer>
    </>
  );
}

export function TaskResultCard({ task, onHide }: { task: Task; onHide: () => void }) {
  const { events, connection, cursor, streamError, transport } = useTaskEvents(task.task_id);
  const [cancelResponse, setCancelResponse] = useState<Task>();
  const [cancelError, setCancelError] = useState<string>();
  const [cancelling, setCancelling] = useState(false);
  let current = cancelResponse && cancelResponse.revision >= task.revision ? cancelResponse : task;
  for (const event of events) {
    const change = stateChangeFromEvent(event);
    if (change && change.revision >= current.revision) {
      current = { ...current, status: change.to_state, status_reason: change.reason, revision: change.revision };
    }
  }
  const terminal = isTerminalTaskStatus(current.status);
  const warnings = events.flatMap((event) => (event.warnings ?? []).map((warning) => ({
    key: `${event.event_id}-${warning.code}-${warning.message}`,
    text: `Event ${event.stream_seq}: ${warning.message}`,
  })));

  const handleCancel = async () => {
    setCancelling(true);
    setCancelError(undefined);
    try {
      setCancelResponse(await cancelTask(task.task_id));
    } catch (error) {
      setCancelError(error instanceof Error ? error.message : String(error));
    } finally {
      setCancelling(false);
    }
  };

  return (
    <Card component="article" aria-label={`${task.kind} task ${task.task_id}`}>
      <CardContent>
        <Stack direction={{ xs: "column", md: "row" }} spacing={1} justifyContent="space-between" alignItems={{ md: "center" }}>
          <Box sx={{ minWidth: 0 }}>
            <Stack direction="row" spacing={1} alignItems="center" flexWrap="wrap" useFlexGap>
              <Typography variant="h6" sx={{ textTransform: "capitalize" }}>{task.kind}</Typography>
              <Chip size="small" color={statusColor(current.status)} label={current.status} />
              <Typography variant="caption" color="text.secondary">stream {connection}{transport ? ` (${transport})` : ""} · cursor {cursor}</Typography>
            </Stack>
            <Typography variant="caption" color="text.secondary" sx={{ overflowWrap: "anywhere" }}>Task ID: {task.task_id}</Typography>
            <Typography variant="body2" color="text.secondary">
              {task.plan.sources.map((source) => source.node_name).join(", ")} → {task.plan.targets.map((target) => target.input).join(", ")}
            </Typography>
          </Box>
          <Stack direction="row" spacing={1} alignItems="center">
            {!terminal && current.status !== "cancelling" && <Button color="warning" variant="outlined" onClick={handleCancel} disabled={cancelling}>
              {cancelling ? <CircularProgress size={18} /> : "Cancel task"}
            </Button>}
            <Tooltip title="Hide locally only. This neither cancels nor deletes the server-side task.">
              <Button onClick={onHide}>Hide</Button>
            </Tooltip>
          </Stack>
        </Stack>
        {current.status_reason && <Alert severity="error" sx={{ mt: 1 }}>{current.status_reason.message}</Alert>}
        {cancelError && <Alert severity="error" sx={{ mt: 1 }}>Cancel failed: {cancelError}</Alert>}
        {warnings.map((warning) => <Alert severity="warning" key={warning.key} sx={{ mt: 1 }}>{warning.text}</Alert>)}
        {streamError && <Alert severity={connection === "error" ? "error" : "warning"} sx={{ mt: 1 }}>
          {connection === "reconnecting" ? `Connection lost; resuming after event ${cursor}. ${streamError}` : streamError}
        </Alert>}
        <Divider sx={{ my: 2 }} />
        {task.kind === "traceroute" ? <TracerouteTable task={task} events={events} /> : <PingTable task={task} events={events} />}
      </CardContent>
    </Card>
  );
}
