"use client";

import { Box, Divider, Drawer, IconButton, Stack, Typography, useMediaQuery, useTheme } from "@mui/material";
import CloseRounded from "@mui/icons-material/CloseRounded";
import type { PingSampleResult } from "@/apis/task-results";
import { formatLoss, formatRTT } from "@/lib/format";
import type { MatrixCell } from "@/lib/ping";
import { formatEndpoint, isTCPReply, tcpFacts } from "@/lib/tcp";

function Stat(props: { label: string; value: string }) {
  return (
    <Box>
      <Typography variant="caption" color="text.secondary" sx={{ display: "block" }}>
        {props.label}
      </Typography>
      <Typography className="cp-tabular" sx={{ fontSize: 17, fontWeight: 650 }}>
        {props.value}
      </Typography>
    </Box>
  );
}

function SampleRow({ sample }: { sample: PingSampleResult }) {
  const reply = sample.replies[0];
  const error = sample.outcomes.find((outcome) => outcome.error)?.error;
  const network = reply ? [reply.asn, reply.isp].filter(Boolean).join(" · ") : "";
  const tcp = reply ? isTCPReply(reply) : false;
  const tcpDetails = tcp ? tcpFacts(reply) : [];
  // Without a reply the outcome says what happened: timeout, error, unreachable.
  const status = sample.outcomes[sample.outcomes.length - 1]?.status ?? "timeout";
  const latency = reply ? (reply.rttMS === undefined ? "no RTT" : `${formatRTT(reply.rttMS)} ms`) : status;
  return (
    <Box
      sx={{
        display: "grid",
        gridTemplateColumns: "34px minmax(0, 1fr) auto",
        gap: 1,
        alignItems: "baseline",
        py: 1,
        borderBottom: "1px solid var(--cp-border)",
      }}
    >
      <Typography variant="caption" color="text.secondary" className="cp-tabular">
        #{sample.sampleSeq}
      </Typography>
      <Box sx={{ minWidth: 0 }}>
        <Typography className="cp-mono" sx={{ fontSize: 13, overflowWrap: "anywhere" }}>
          {reply ? formatEndpoint(reply.peer, tcp ? reply.peer_port : undefined) : "No reply"}
        </Typography>
        {reply?.rdns && (
          <Typography variant="caption" color="text.secondary" sx={{ display: "block", overflowWrap: "anywhere" }}>
            {reply.rdns}
          </Typography>
        )}
        {network && (
          <Typography variant="caption" color="text.secondary" sx={{ display: "block" }}>
            {network}
          </Typography>
        )}
        {reply?.location && (
          <Typography variant="caption" color="text.secondary" sx={{ display: "block" }}>
            {reply.location}
          </Typography>
        )}
        {tcpDetails.length > 0 && (
          <Typography variant="caption" color="text.secondary" className="cp-tabular" sx={{ display: "block" }}>
            {tcpDetails.join(" · ")}
          </Typography>
        )}
        {!reply && error && (
          <Typography variant="caption" sx={{ display: "block", color: "var(--cp-danger)" }}>
            {error.message}
          </Typography>
        )}
      </Box>
      <Box sx={{ textAlign: "right" }}>
        <Typography
          className="cp-tabular"
          sx={{ fontSize: 13, fontWeight: 600, color: reply ? "var(--cp-text)" : "var(--cp-text-3)" }}
        >
          {latency}
        </Typography>
        {reply && (
          <Typography variant="caption" color="text.secondary" className="cp-tabular">
            TTL {reply.received_ttl ?? "—"} · {reply.size ?? "—"} B
          </Typography>
        )}
      </Box>
    </Box>
  );
}

// Per-cell detail: a right drawer on desktop, a bottom sheet on phones.
export function CellDetail(props: { cell: MatrixCell | null; onClose: () => void }) {
  const { cell, onClose } = props;
  const theme = useTheme();
  const compact = useMediaQuery(theme.breakpoints.down("sm"));
  const resolved = cell ? Array.from(new Set(cell.raw.samples.flatMap((sample) => sample.resolvedIPs))) : [];
  return (
    <Drawer
      open={Boolean(cell)}
      onClose={onClose}
      anchor={compact ? "bottom" : "right"}
      slotProps={{
        paper: {
          sx: compact
            ? { width: "100%", maxHeight: "85vh", borderRadius: "16px 16px 0 0" }
            : { width: 440, maxWidth: "100vw" },
        },
      }}
    >
      {cell && (
        <Box sx={{ display: "flex", flexDirection: "column", maxHeight: "100%" }}>
          <Stack
            direction="row"
            spacing={1}
            alignItems="center"
            sx={{ px: 2.5, py: 2, borderBottom: "1px solid var(--cp-border)" }}
          >
            <Box sx={{ minWidth: 0, flex: 1 }}>
              <Typography className="cp-mono" sx={{ fontSize: 14, fontWeight: 650, overflowWrap: "anywhere" }}>
                {cell.sourceName} → {cell.target}
              </Typography>
              <Typography variant="caption" color="text.secondary">
                {cell.received} of {cell.sent} probes answered
              </Typography>
            </Box>
            <IconButton aria-label="Close details" onClick={onClose}>
              <CloseRounded fontSize="small" />
            </IconButton>
          </Stack>
          <Box className="cp-scroll" sx={{ overflowY: "auto", px: 2.5, py: 2 }}>
            <Box sx={{ display: "grid", gridTemplateColumns: "repeat(4, minmax(0, 1fr))", gap: 1.5 }}>
              <Stat label="Average" value={cell.avg === undefined ? "—" : `${formatRTT(cell.avg)} ms`} />
              <Stat label="Min" value={cell.min === undefined ? "—" : `${formatRTT(cell.min)} ms`} />
              <Stat label="Max" value={cell.max === undefined ? "—" : `${formatRTT(cell.max)} ms`} />
              <Stat label="Loss" value={formatLoss(cell.lossPercent)} />
            </Box>
            {resolved.length > 0 && (
              <Typography variant="caption" color="text.secondary" sx={{ display: "block", mt: 1.5 }}>
                Resolved to <Box component="span" className="cp-mono">{resolved.join(", ")}</Box>
              </Typography>
            )}
            <Divider sx={{ my: 2 }} />
            <Typography variant="caption" color="text.secondary" sx={{ display: "block", mb: 0.5, fontWeight: 600 }}>
              Probes
            </Typography>
            {cell.raw.samples.length === 0 ? (
              <Typography variant="body2" color="text.secondary" sx={{ py: 2 }}>
                Waiting for the first probe…
              </Typography>
            ) : (
              cell.raw.samples.map((sample) => <SampleRow key={sample.sampleSeq} sample={sample} />)
            )}
          </Box>
        </Box>
      )}
    </Drawer>
  );
}
