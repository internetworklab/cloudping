"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import {
  Alert,
  Box,
  Button,
  ButtonBase,
  Card,
  Dialog,
  DialogContent,
  DialogTitle,
  Divider,
  IconButton,
  ListItemIcon,
  ListItemText,
  Menu,
  MenuItem,
  Stack,
  Tooltip,
  Typography,
  useMediaQuery,
  useTheme,
} from "@mui/material";
import ContentCopyRounded from "@mui/icons-material/ContentCopyRounded";
import ExpandLessRounded from "@mui/icons-material/ExpandLessRounded";
import ExpandMoreRounded from "@mui/icons-material/ExpandMoreRounded";
import InfoOutlined from "@mui/icons-material/InfoOutlined";
import MoreHorizRounded from "@mui/icons-material/MoreHorizRounded";
import NetworkPingRounded from "@mui/icons-material/NetworkPingRounded";
import RouteRounded from "@mui/icons-material/RouteRounded";
import StopRounded from "@mui/icons-material/StopRounded";
import VisibilityOffOutlined from "@mui/icons-material/VisibilityOffOutlined";
import { cancelTask } from "@/apis/task-client";
import { aggregatePingEvents, aggregateTracerouteEvents } from "@/apis/task-results";
import { isTerminalTaskStatus, stateChangeFromEvent, type Task, type TaskError, type TaskStatus } from "@/apis/task-types";
import { useTaskEvents } from "@/apis/useTaskEvents";
import { CellDetail } from "@/components/CellDetail";
import { PingMatrix } from "@/components/PingMatrix";
import { StatusPill } from "@/components/StatusPill";
import { TracerouteView } from "@/components/TracerouteView";
import { countLabel, formatDateTime, formatDuration, formatRelativeTime } from "@/lib/format";
import { buildPingMatrix, matrixToText, type MatrixOrientation } from "@/lib/ping";
import { buildTraceroute, tracerouteToText } from "@/lib/traceroute";

export function TaskIcon({ kind }: { kind: string }) {
  return (
    <Box
      sx={{
        width: 32,
        height: 32,
        flexShrink: 0,
        borderRadius: "9px",
        display: "grid",
        placeItems: "center",
        backgroundColor: "var(--cp-surface-2)",
        color: "var(--cp-text-2)",
      }}
    >
      {kind === "traceroute" ? <RouteRounded sx={{ fontSize: 18 }} /> : <NetworkPingRounded sx={{ fontSize: 18 }} />}
    </Box>
  );
}

function targetList(task: Task): string {
  return task.plan.targets.map((target) => target.input).join(", ");
}

// Collapsed: one row of metadata. No event stream is opened until expanded.
function CollapsedTask(props: { task: Task; onToggle: () => void }) {
  const { task, onToggle } = props;
  const protocol = (task.plan.effective.l4_packet_type || "icmp").toUpperCase();
  return (
    <Card component="article" sx={{ "&:hover": { borderColor: "var(--cp-border-strong)" } }}>
      <ButtonBase
        onClick={onToggle}
        aria-expanded={false}
        sx={{
          display: "flex",
          alignItems: "center",
          gap: 1.5,
          width: "100%",
          textAlign: "left",
          px: { xs: 1.5, sm: 2 },
          py: 1.25,
          borderRadius: "14px",
        }}
      >
        <TaskIcon kind={task.kind} />
        <Box sx={{ minWidth: 0, flex: 1 }}>
          <Stack direction="row" spacing={1} alignItems="center">
            <Typography sx={{ fontWeight: 600, textTransform: "capitalize" }}>{task.kind}</Typography>
            {protocol !== "ICMP" && (
              <Typography variant="caption" color="text.secondary" sx={{ fontWeight: 600 }}>
                {protocol}
              </Typography>
            )}
            <StatusPill status={task.status} />
          </Stack>
          <Typography
            variant="body2"
            color="text.secondary"
            noWrap
            className="cp-mono"
            sx={{ fontSize: 12.5, mt: 0.25 }}
          >
            {targetList(task)} · {countLabel(task.plan.sources.length, "location")} · {formatRelativeTime(task.created_at)}
          </Typography>
        </Box>
        <ExpandMoreRounded sx={{ color: "var(--cp-text-3)" }} />
      </ButtonBase>
    </Card>
  );
}

function ExpandedTask(props: {
  task: Task;
  onToggle: () => void;
  onHide: () => void;
  onStatusChange: (taskId: string, status: TaskStatus, revision: number, reason?: TaskError) => void;
}) {
  const { task, onToggle, onHide, onStatusChange } = props;
  const { events, connection, cursor, streamError, transport } = useTaskEvents(task.task_id);
  const [cancelResponse, setCancelResponse] = useState<Task>();
  const [cancelError, setCancelError] = useState<string>();
  const [cancelling, setCancelling] = useState(false);
  const [selectedKey, setSelectedKey] = useState<string | null>(null);
  const [menuAnchor, setMenuAnchor] = useState<HTMLElement | null>(null);
  const [detailsOpen, setDetailsOpen] = useState(false);
  const theme = useTheme();
  const narrow = useMediaQuery(theme.breakpoints.down("md"));
  // On narrow screens start with fewer columns so more of the matrix is visible.
  const [orientation, setOrientation] = useState<MatrixOrientation>(
    narrow && task.plan.sources.length > task.plan.targets.length ? "sources-rows" : "targets-rows",
  );

  let current = cancelResponse && cancelResponse.revision >= task.revision ? cancelResponse : task;
  for (const event of events) {
    const change = stateChangeFromEvent(event);
    if (change && change.revision >= current.revision) {
      current = { ...current, status: change.to_state, status_reason: change.reason, revision: change.revision };
    }
  }
  const terminal = isTerminalTaskStatus(current.status);
  // State changes arrive on the event stream; hand them to the list so a
  // collapsed row never shows a stale status.
  const statusRef = useRef({ status: current.status, revision: current.revision, reason: current.status_reason });
  statusRef.current = { status: current.status, revision: current.revision, reason: current.status_reason };
  useEffect(() => {
    const latest = statusRef.current;
    onStatusChange(task.task_id, latest.status, latest.revision, latest.reason);
    // Only a new status or revision is worth reporting.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [task.task_id, current.status, current.revision]);
  const reconnecting = !terminal && connection === "reconnecting";
  const effective = task.plan.effective;
  const traceroute = task.kind === "traceroute";

  const pingResults = useMemo(
    () => (traceroute ? undefined : aggregatePingEvents(task, events)),
    [traceroute, task, events],
  );
  const matrix = useMemo(
    () => (pingResults ? buildPingMatrix(task, pingResults, orientation) : undefined),
    [pingResults, task, orientation],
  );
  const traceResults = useMemo(
    () => (traceroute ? aggregateTracerouteEvents(task, events) : undefined),
    [traceroute, task, events],
  );
  const traceModel = useMemo(
    () => (traceResults ? buildTraceroute(task, traceResults) : undefined),
    [traceResults, task],
  );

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

  const copyText = async () => {
    setMenuAnchor(null);
    const text = matrix ? matrixToText(matrix) : traceModel ? tracerouteToText(traceModel) : "";
    if (!text) return;
    try {
      await navigator.clipboard.writeText(text);
    } catch {
      // Clipboard access can be denied; nothing else to do.
    }
  };

  const detailRows: [string, string][] = [
    ["Task ID", task.task_id],
    ["Status", current.status],
    ["Transport", transport ? `WebRTC DataChannel, signaling over ${transport}` : "connecting"],
    ["Events received", String(cursor)],
    ["Created", formatDateTime(task.created_at)],
    ["Finished", formatDateTime(current.finished_at)],
    ["Probes", effective.count === -1 ? "continuous" : String(effective.count)],
    ["Interval", formatDuration(effective.interval_ms)],
    ["Timeout", formatDuration(effective.pkt_timeout_ms)],
    ["Protocol", (effective.l4_packet_type || "icmp").toUpperCase()],
  ];
  if (traceroute) {
    detailRows.push(["First TTL", String(effective.first_ttl ?? 1)], ["Max hops", String(effective.max_hops ?? 30)]);
  }
  if (streamError) detailRows.push(["Stream", streamError]);

  const probes = effective.count === -1 ? "continuous" : `${effective.count} probes each`;
  const summary = `from ${countLabel(task.plan.sources.length, "location")} · ${probes} · ${formatDuration(effective.interval_ms)} apart · ${(effective.l4_packet_type || "icmp").toUpperCase()}`;

  return (
    <Card component="article" aria-label={`${task.kind} task`}>
      <Box sx={{ p: { xs: 2, sm: 2.5 } }}>
        <Stack direction="row" spacing={1.5} alignItems="flex-start">
          <TaskIcon kind={task.kind} />
          <Box sx={{ minWidth: 0, flex: 1 }}>
            <Stack direction="row" spacing={1} alignItems="center" flexWrap="wrap" useFlexGap>
              <Typography sx={{ fontSize: 15, fontWeight: 650, textTransform: "capitalize" }}>{task.kind}</Typography>
              <StatusPill status={current.status} reconnecting={reconnecting} />
              <Typography variant="caption" color="text.secondary">
                {formatRelativeTime(task.created_at)}
              </Typography>
            </Stack>
            <Typography className="cp-mono" sx={{ mt: 0.5, fontSize: 13, overflowWrap: "anywhere" }}>
              {targetList(task)}
            </Typography>
            <Typography variant="caption" color="text.secondary" sx={{ display: "block", mt: 0.25 }}>
              {summary}
            </Typography>
          </Box>
          <Stack direction="row" spacing={0.5} alignItems="center">
            {!terminal && current.status !== "cancelling" && (
              <Button
                size="small"
                color="error"
                variant="outlined"
                onClick={() => void handleCancel()}
                disabled={cancelling}
                startIcon={<StopRounded fontSize="small" />}
              >
                {cancelling ? "Stopping…" : "Stop"}
              </Button>
            )}
            <Tooltip title="Collapse">
              <IconButton aria-label="Collapse" onClick={onToggle}>
                <ExpandLessRounded />
              </IconButton>
            </Tooltip>
            <Tooltip title="More actions">
              <IconButton
                aria-label="More actions"
                aria-haspopup="menu"
                onClick={(event) => setMenuAnchor(event.currentTarget)}
              >
                <MoreHorizRounded />
              </IconButton>
            </Tooltip>
          </Stack>
        </Stack>

        {current.status_reason && (
          <Alert severity="error" sx={{ mt: 1.5 }}>
            {current.status_reason.message}
          </Alert>
        )}
        {cancelError && (
          <Alert severity="error" sx={{ mt: 1.5 }}>
            Could not stop the task: {cancelError}
          </Alert>
        )}
        {/* A dropped stream is shown by the StatusPill alone; details stay in the console and Task details. */}
        {connection === "error" && streamError && (
          <Alert severity="error" sx={{ mt: 1.5 }}>
            {streamError}
          </Alert>
        )}

        <Divider sx={{ my: 2 }} />
        {matrix && pingResults ? (
          <PingMatrix
            matrix={matrix}
            finished={terminal}
            issues={pingResults.issues}
            onToggleOrientation={() =>
              setOrientation((value) => (value === "targets-rows" ? "sources-rows" : "targets-rows"))
            }
            onSelectCell={(cell) => setSelectedKey(cell.key)}
          />
        ) : traceResults ? (
          <TracerouteView task={task} results={traceResults} />
        ) : null}
      </Box>

      <CellDetail cell={matrix && selectedKey ? (matrix.cells.get(selectedKey) ?? null) : null} onClose={() => setSelectedKey(null)} />

      <Menu
        anchorEl={menuAnchor}
        open={Boolean(menuAnchor)}
        onClose={() => setMenuAnchor(null)}
        anchorOrigin={{ vertical: "bottom", horizontal: "right" }}
        transformOrigin={{ vertical: "top", horizontal: "right" }}
      >
        <MenuItem onClick={() => void copyText()}>
          <ListItemIcon>
            <ContentCopyRounded fontSize="small" />
          </ListItemIcon>
          <ListItemText>Copy as text</ListItemText>
        </MenuItem>
        <MenuItem
          onClick={() => {
            setMenuAnchor(null);
            setDetailsOpen(true);
          }}
        >
          <ListItemIcon>
            <InfoOutlined fontSize="small" />
          </ListItemIcon>
          <ListItemText>Task details</ListItemText>
        </MenuItem>
        <MenuItem
          onClick={() => {
            setMenuAnchor(null);
            onHide();
          }}
        >
          <ListItemIcon>
            <VisibilityOffOutlined fontSize="small" />
          </ListItemIcon>
          <ListItemText primary="Hide" secondary="Removes it from this page only" />
        </MenuItem>
      </Menu>

      <Dialog open={detailsOpen} onClose={() => setDetailsOpen(false)} fullWidth maxWidth="xs">
        <DialogTitle sx={{ fontSize: 16, fontWeight: 600 }}>Task details</DialogTitle>
        <DialogContent>
          <Box sx={{ display: "grid", gridTemplateColumns: "auto minmax(0, 1fr)", gap: 1, columnGap: 2.5 }}>
            {detailRows.map(([label, value]) => (
              <Box key={label} sx={{ display: "contents" }}>
                <Typography variant="caption" color="text.secondary">
                  {label}
                </Typography>
                <Typography variant="body2" className="cp-mono" sx={{ fontSize: 12.5, overflowWrap: "anywhere" }}>
                  {value}
                </Typography>
              </Box>
            ))}
          </Box>
        </DialogContent>
      </Dialog>
    </Card>
  );
}

export function ProbeTaskCard(props: {
  task: Task;
  expanded: boolean;
  onToggle: () => void;
  onHide: () => void;
  onStatusChange: (taskId: string, status: TaskStatus, revision: number, reason?: TaskError) => void;
}) {
  return props.expanded ? (
    <ExpandedTask
      task={props.task}
      onToggle={props.onToggle}
      onHide={props.onHide}
      onStatusChange={props.onStatusChange}
    />
  ) : (
    <CollapsedTask task={props.task} onToggle={props.onToggle} />
  );
}
