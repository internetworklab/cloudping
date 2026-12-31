"use client";

import { Box, Typography } from "@mui/material";
import type { TaskStatus } from "@/apis/task-types";

const labels: Record<TaskStatus, string> = {
  pending: "Starting",
  running: "Live",
  pausing: "Pausing",
  paused: "Paused",
  cancelling: "Stopping",
  cancelled: "Cancelled",
  completed: "Done",
  failed: "Failed",
};

const tones: Record<TaskStatus, { fg: string; bg: string; pulse?: boolean }> = {
  pending: { fg: "var(--cp-accent)", bg: "var(--cp-accent-soft)", pulse: true },
  running: { fg: "var(--cp-accent)", bg: "var(--cp-accent-soft)", pulse: true },
  pausing: { fg: "var(--cp-warning)", bg: "var(--cp-lat-fair-bg)" },
  paused: { fg: "var(--cp-warning)", bg: "var(--cp-lat-fair-bg)" },
  cancelling: { fg: "var(--cp-warning)", bg: "var(--cp-lat-fair-bg)" },
  cancelled: { fg: "var(--cp-text-2)", bg: "var(--cp-surface-2)" },
  completed: { fg: "var(--cp-success)", bg: "var(--cp-lat-excellent-bg)" },
  failed: { fg: "var(--cp-danger)", bg: "var(--cp-lat-poor-bg)" },
};

export function StatusPill(props: { status: TaskStatus; reconnecting?: boolean }) {
  const tone = tones[props.status] ?? tones.cancelled;
  return (
    <Box
      sx={{
        display: "inline-flex",
        alignItems: "center",
        gap: 0.75,
        px: 1,
        height: 22,
        borderRadius: 999,
        backgroundColor: tone.bg,
        color: tone.fg,
      }}
    >
      <Box
        className={tone.pulse ? "cp-pulse" : undefined}
        sx={{ width: 7, height: 7, borderRadius: "50%", backgroundColor: "currentColor" }}
      />
      <Typography component="span" sx={{ fontSize: 12, fontWeight: 600, lineHeight: 1 }}>
        {props.reconnecting ? "Reconnecting…" : (labels[props.status] ?? props.status)}
      </Typography>
    </Box>
  );
}

