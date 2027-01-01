"use client";

import { useMemo } from "react";
import { Box, Stack, Typography } from "@mui/material";
import PlaceOutlined from "@mui/icons-material/PlaceOutlined";
import { useSources } from "@/apis/useSources";
import {
  dnsStatusLabel,
  dnsStatusTone,
  dnsTransportLabel,
  type DNSCellModel,
  type DNSModel,
  type DNSSampleModel,
  type DNSStatusTone,
} from "@/lib/dns";
import { flagEmoji, formatRTT } from "@/lib/format";

const tones: Record<DNSStatusTone, { fg: string; bg: string }> = {
  ok: { fg: "var(--cp-success)", bg: "var(--cp-lat-excellent-bg)" },
  neutral: { fg: "var(--cp-text-2)", bg: "var(--cp-surface-2)" },
  warning: { fg: "var(--cp-warning)", bg: "var(--cp-lat-fair-bg)" },
  error: { fg: "var(--cp-danger)", bg: "var(--cp-lat-poor-bg)" },
};

function SampleRow({ sample }: { sample: DNSSampleModel }) {
  const tone = tones[dnsStatusTone(sample)];
  return (
    <Box
      sx={{
        display: "grid",
        gridTemplateColumns: {
          xs: "34px minmax(0, 1fr) auto",
          md: "44px 150px minmax(0, 1fr) 110px",
        },
        gap: { xs: 1, md: 2 },
        alignItems: "baseline",
        px: 1.5,
        py: 1.25,
        borderBottom: "1px solid var(--cp-border)",
        "&:last-of-type": { borderBottom: 0 },
      }}
    >
      <Typography variant="caption" color="text.secondary" className="cp-tabular">
        #{sample.sampleSeq}
      </Typography>
      <Box sx={{ gridColumn: { xs: "2 / -1", md: "auto" } }}>
        <Box
          component="span"
          sx={{
            display: "inline-flex",
            alignItems: "center",
            px: 1,
            height: 22,
            borderRadius: 999,
            fontSize: 12,
            fontWeight: 600,
            backgroundColor: tone.bg,
            color: tone.fg,
          }}
        >
          {dnsStatusLabel(sample)}
        </Box>
      </Box>
      <Box sx={{ minWidth: 0, gridColumn: { xs: "1 / -1", md: "auto" }, gridRow: { xs: 2, md: "auto" } }}>
        {sample.answers.length === 0 ? (
          <Typography variant="body2" color="text.secondary">
            No answers
          </Typography>
        ) : (
          <Typography className="cp-mono" sx={{ fontSize: 13, overflowWrap: "anywhere" }}>
            {sample.answers.join(", ")}
          </Typography>
        )}
        {sample.answersTruncated && (
          <Typography variant="caption" color="text.secondary" sx={{ display: "block" }}>
            The Hub truncated the answer list for this result.
          </Typography>
        )}
        {sample.error && (
          <Typography variant="caption" sx={{ display: "block", color: "var(--cp-danger)" }}>
            {sample.error.code}: {sample.error.message}
          </Typography>
        )}
      </Box>
      <Typography
        className="cp-tabular"
        sx={{ fontSize: 13, fontWeight: 600, textAlign: "right", gridColumn: { xs: "1 / -1", md: "auto" } }}
      >
        {sample.elapsedMS === undefined ? "—" : `${formatRTT(sample.elapsedMS)} ms`}
      </Typography>
    </Box>
  );
}

function CellCard(props: { cell: DNSCellModel; place?: string; finished: boolean }) {
  const { cell, place, finished } = props;
  return (
    <Box sx={{ border: "1px solid var(--cp-border)", borderRadius: "12px", overflow: "hidden" }}>
      <Stack
        direction="row"
        spacing={1}
        alignItems="center"
        sx={{ px: 1.5, py: 1, backgroundColor: "var(--cp-surface-2)", borderBottom: "1px solid var(--cp-border)" }}
      >
        <PlaceOutlined sx={{ fontSize: 16, color: "var(--cp-text-3)" }} />
        <Typography className="cp-mono" sx={{ fontSize: 13, fontWeight: 600 }}>
          {cell.sourceName.toUpperCase()}
        </Typography>
        {place && (
          <Typography variant="caption" color="text.secondary" noWrap>
            {place}
          </Typography>
        )}
        <Box sx={{ flex: 1 }} />
        <Typography variant="caption" color="text.secondary">
          {cell.sent === 0
            ? finished ? "no result" : "waiting"
            : `${cell.replied} of ${cell.sent} answered`}
        </Typography>
      </Stack>
      <Box sx={{ px: 1.5, py: 1, borderBottom: "1px solid var(--cp-border)" }}>
        <Typography className="cp-mono" sx={{ fontSize: 13, fontWeight: 600, overflowWrap: "anywhere" }}>
          {cell.query} @ {cell.resolver}
        </Typography>
        <Typography variant="caption" color="text.secondary" sx={{ display: "block" }}>
          {cell.queryType ? cell.queryType.toUpperCase() : "?"} over {cell.transport ? dnsTransportLabel(cell.transport) : "?"}
          {cell.serverName ? ` · server name ${cell.serverName}` : ""}
          {cell.min !== undefined && cell.max !== undefined
            ? ` · ${formatRTT(cell.min)}–${formatRTT(cell.max)} ms`
            : ""}
        </Typography>
      </Box>
      {cell.samples.length === 0 ? (
        <Typography variant="body2" color="text.secondary" sx={{ px: 2, py: 2 }}>
          {finished ? "No result was reported for this cell." : "Waiting for the first query result…"}
        </Typography>
      ) : (
        cell.samples.map((sample) => <SampleRow key={sample.sampleSeq} sample={sample} />)
      )}
    </Box>
  );
}

// One block per source and expanded query/resolver pair, one row per round.
export function DNSView(props: { model: DNSModel; finished: boolean }) {
  const { model, finished } = props;
  const sources = useSources();
  const place = useMemo(() => {
    const map = new Map<string, string>();
    for (const source of sources.data ?? []) {
      const text = [flagEmoji(source.country_code), source.city ?? source.country_code].filter(Boolean).join(" ");
      if (text) map.set(source.node_name, text);
    }
    return map;
  }, [sources.data]);
  return (
    <Stack spacing={2}>
      {model.cells.map((cell) => (
        <CellCard key={cell.key} cell={cell} place={place.get(cell.sourceName)} finished={finished} />
      ))}
      {model.issues.length > 0 && (
        <Typography variant="caption" color="text.secondary" title={model.issues.slice(0, 5).join("\n")}>
          {model.issues.length} event{model.issues.length === 1 ? "" : "s"} could not be interpreted
        </Typography>
      )}
    </Stack>
  );
}
