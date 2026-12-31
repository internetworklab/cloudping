"use client";

import { useMemo } from "react";
import { Box, Stack, Typography } from "@mui/material";
import PlaceOutlined from "@mui/icons-material/PlaceOutlined";
import type { TracerouteResults } from "@/apis/task-results";
import type { Task } from "@/apis/task-types";
import { useSources } from "@/apis/useSources";
import { latencyColors } from "@/design/latency";
import { flagEmoji, formatRTT } from "@/lib/format";
import { buildTraceroute, type TraceHop, type TracePath } from "@/lib/traceroute";

function HopRow(props: { hop: TraceHop; maxAvg: number }) {
  const { hop, maxAvg } = props;
  const primary = hop.peers[0];
  const network = primary ? [primary.asn, primary.isp].filter(Boolean).join(" · ") : "";
  const location = primary?.location ?? "";
  return (
    <Box
      sx={{
        display: "grid",
        gridTemplateColumns: {
          xs: "28px minmax(0, 1fr) auto",
          md: "32px minmax(0, 1.7fr) minmax(0, 1.1fr) minmax(0, 1fr) 160px",
        },
        gap: { xs: 1, md: 2 },
        alignItems: "center",
        px: 1.5,
        py: 1.25,
        borderBottom: "1px solid var(--cp-border)",
        "&:last-of-type": { borderBottom: 0 },
      }}
    >
      <Box
        className="cp-tabular"
        sx={{
          width: 26,
          height: 26,
          borderRadius: "50%",
          display: "grid",
          placeItems: "center",
          fontSize: 12,
          fontWeight: 600,
          backgroundColor: "var(--cp-surface-2)",
          color: "var(--cp-text-2)",
        }}
      >
        {hop.hop}
      </Box>
      <Box sx={{ minWidth: 0 }}>
        {hop.peers.length === 0 ? (
          <Typography variant="body2" color="text.secondary">
            No reply
          </Typography>
        ) : (
          hop.peers.map((peer) => (
            <Box key={`${peer.peer}|${peer.rdns ?? ""}`} sx={{ "& + &": { mt: 0.75 } }}>
              <Typography className="cp-mono" sx={{ fontSize: 13, fontWeight: 600, overflowWrap: "anywhere" }}>
                {peer.peer}
              </Typography>
              {peer.rdns && (
                <Typography variant="caption" color="text.secondary" sx={{ display: "block", overflowWrap: "anywhere" }}>
                  {peer.rdns}
                </Typography>
              )}
              {(peer.asn || peer.isp || peer.location) && (
                <Typography variant="caption" color="text.secondary" sx={{ display: { xs: "block", md: "none" } }}>
                  {[peer.asn, peer.isp, peer.location].filter(Boolean).join(" · ")}
                </Typography>
              )}
            </Box>
          ))
        )}
      </Box>
      <Typography
        variant="body2"
        color="text.secondary"
        sx={{ display: { xs: "none", md: "block" }, overflow: "hidden", textOverflow: "ellipsis" }}
      >
        {network}
      </Typography>
      <Typography variant="body2" color="text.secondary" sx={{ display: { xs: "none", md: "block" } }}>
        {location}
      </Typography>
      <Box sx={{ minWidth: 0 }}>
        <Stack direction="row" spacing={1.25} alignItems="center" justifyContent="flex-end">
          {hop.avg !== undefined && (
            <Box
              sx={{
                display: { xs: "none", sm: "block" },
                flex: 1,
                minWidth: 40,
                height: 4,
                borderRadius: 2,
                backgroundColor: "var(--cp-surface-2)",
                overflow: "hidden",
              }}
            >
              <Box
                sx={{
                  height: "100%",
                  width: `${Math.max(4, (hop.avg / Math.max(maxAvg, 1)) * 100)}%`,
                  borderRadius: 2,
                  backgroundColor: latencyColors(hop.avg).fg,
                }}
              />
            </Box>
          )}
          <Typography className="cp-tabular" sx={{ fontSize: 14, fontWeight: 650, minWidth: 72, textAlign: "right" }}>
            {hop.avg === undefined ? "—" : `${formatRTT(hop.avg)} ms`}
          </Typography>
        </Stack>
        <Typography
          variant="caption"
          color="text.secondary"
          className="cp-tabular"
          sx={{ display: "block", mt: 0.5, textAlign: "right" }}
        >
          {hop.received}/{hop.sent} replies
          {hop.min !== undefined && hop.max !== undefined ? ` · ${formatRTT(hop.min)}–${formatRTT(hop.max)}` : ""}
        </Typography>
      </Box>
    </Box>
  );
}

function PathCard(props: { path: TracePath; place?: string }) {
  const { path, place } = props;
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
          {path.sourceName.toUpperCase()}
        </Typography>
        {place && (
          <Typography variant="caption" color="text.secondary" noWrap>
            {place}
          </Typography>
        )}
        <Box sx={{ flex: 1 }} />
        <Typography variant="caption" color="text.secondary">
          {path.hops.length === 0 ? "waiting" : path.reached ? `${path.hops.length} hops` : "destination not reached"}
        </Typography>
      </Stack>
      {path.hops.length === 0 ? (
        <Typography variant="body2" color="text.secondary" sx={{ px: 2, py: 2 }}>
          Waiting for hop events…
        </Typography>
      ) : (
        path.hops.map((hop) => <HopRow key={hop.hop} hop={hop} maxAvg={path.maxAvg} />)
      )}
    </Box>
  );
}

// One block per source, one row per hop.
export function TracerouteView(props: { task: Task; results: TracerouteResults }) {
  const { task, results } = props;
  const model = useMemo(() => buildTraceroute(task, results), [task, results]);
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
      {model.paths.map((path) => (
        <PathCard key={path.key} path={path} place={place.get(path.sourceName)} />
      ))}
      {model.issues.length > 0 && (
        <Typography variant="caption" color="text.secondary" title={model.issues.slice(0, 5).join("\n")}>
          {model.issues.length} event{model.issues.length === 1 ? "" : "s"} could not be interpreted
        </Typography>
      )}
    </Stack>
  );
}
