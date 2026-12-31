"use client";

import { useState } from "react";
import { Box, ButtonBase, Card, IconButton, Stack, Tooltip, Typography } from "@mui/material";
import CloseRounded from "@mui/icons-material/CloseRounded";
import ExpandLessRounded from "@mui/icons-material/ExpandLessRounded";
import ExpandMoreRounded from "@mui/icons-material/ExpandMoreRounded";
import TravelExploreRounded from "@mui/icons-material/TravelExploreRounded";
import { useIPQueryByProvider, type IPQueryLister, type IPQueryResultEntry } from "@/apis/ip-query";
import { Segmented } from "@/components/Segmented";
import { flagEmoji, formatCoordinates } from "@/lib/format";

function Row(props: { label: string; value?: string; mono?: boolean; prefix?: string }) {
  if (!props.value) return null;
  return (
    <Box sx={{ display: "contents" }}>
      <Typography variant="caption" color="text.secondary">
        {props.label}
      </Typography>
      <Typography
        variant="body2"
        className={props.mono ? "cp-mono" : undefined}
        sx={{ fontSize: 13, overflowWrap: "anywhere" }}
      >
        {props.prefix ? `${props.prefix} ` : ""}
        {props.value}
      </Typography>
    </Box>
  );
}

function IpCard(props: { ip: string; entry?: IPQueryResultEntry; waiting: boolean }) {
  const { ip, entry, waiting } = props;
  const info = entry?.result;
  return (
    <Box sx={{ p: 2, border: "1px solid var(--cp-border)", borderRadius: "12px" }}>
      <Typography className="cp-mono" sx={{ fontSize: 14, fontWeight: 650, overflowWrap: "anywhere" }}>
        {ip}
      </Typography>
      {entry?.err ? (
        <Typography variant="body2" sx={{ mt: 1, color: "var(--cp-danger)" }}>
          {entry.err}
        </Typography>
      ) : !info ? (
        <Typography variant="body2" color="text.secondary" sx={{ mt: 1 }}>
          {waiting ? "Looking up…" : "No data"}
        </Typography>
      ) : (
        <Box sx={{ mt: 1.5, display: "grid", gridTemplateColumns: "auto minmax(0, 1fr)", gap: 0.75, columnGap: 2 }}>
          <Row label="ASN" value={info.ASN} mono />
          <Row label="ISP" value={info.ISP} />
          <Row label="Country" value={info.Country} prefix={flagEmoji(info.ISO3166Alpha2)} />
          <Row label="Region" value={info.Region} />
          <Row label="City" value={info.City} />
          <Row label="Location" value={info.Location} />
          <Row label="Coordinates" value={formatCoordinates(info.Exact)} mono />
        </Box>
      )}
    </Box>
  );
}

// One card per IP address, one provider at a time.
export function IpLookupCard(props: {
  ips: string[];
  providers: string[] | undefined;
  lister: IPQueryLister;
  expanded: boolean;
  onToggle: () => void;
  onRemove: () => void;
}) {
  const { ips, providers, lister, expanded, onToggle, onRemove } = props;
  const [preferred, setPreferred] = useState<string>();
  const providerMap = useIPQueryByProvider(lister, expanded ? ips : [], providers, 0);
  const names = providers ?? Object.keys(providerMap);
  const active = preferred && names.includes(preferred) ? preferred : (names[0] ?? "");
  const state = providerMap[active];
  const results = state?.results ?? [];
  const running = state?.isRunning ?? false;
  const asns = new Set(results.map((entry) => entry.result?.ASN).filter(Boolean)).size;
  const countries = new Set(results.map((entry) => entry.result?.Country).filter(Boolean)).size;
  const isps = new Set(results.map((entry) => entry.result?.ISP).filter(Boolean)).size;

  if (!expanded) {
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
            <TravelExploreRounded sx={{ fontSize: 18 }} />
          </Box>
          <Box sx={{ minWidth: 0, flex: 1 }}>
            <Typography sx={{ fontWeight: 600 }}>IP lookup</Typography>
            <Typography variant="body2" color="text.secondary" noWrap className="cp-mono" sx={{ fontSize: 12.5, mt: 0.25 }}>
              {ips.join(", ")}
            </Typography>
          </Box>
          <ExpandMoreRounded sx={{ color: "var(--cp-text-3)" }} />
        </ButtonBase>
      </Card>
    );
  }

  return (
    <Card component="article" aria-label="IP lookup">
      <Box sx={{ p: { xs: 2, sm: 2.5 } }}>
        <Stack direction="row" spacing={1.5} alignItems="flex-start">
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
            <TravelExploreRounded sx={{ fontSize: 18 }} />
          </Box>
          <Box sx={{ minWidth: 0, flex: 1 }}>
            <Stack direction="row" spacing={1} alignItems="center">
              <Typography sx={{ fontSize: 15, fontWeight: 650 }}>IP lookup</Typography>
              <Typography variant="caption" color="text.secondary">
                {running ? "looking up…" : "done"}
              </Typography>
            </Stack>
            <Typography className="cp-mono" sx={{ mt: 0.5, fontSize: 13, overflowWrap: "anywhere" }}>
              {ips.join(", ")}
            </Typography>
          </Box>
          <Tooltip title="Collapse">
            <IconButton aria-label="Collapse" onClick={onToggle}>
              <ExpandLessRounded />
            </IconButton>
          </Tooltip>
          <Tooltip title="Remove from this page">
            <IconButton aria-label="Remove" onClick={onRemove}>
              <CloseRounded fontSize="small" />
            </IconButton>
          </Tooltip>
        </Stack>

        {names.length > 1 && (
          <Box sx={{ mt: 2 }}>
            <Segmented
              ariaLabel="IP information provider"
              size="sm"
              options={names.map((name) => ({ value: name, label: name }))}
              value={active}
              onChange={setPreferred}
            />
          </Box>
        )}

        {state?.error && (
          <Typography variant="body2" sx={{ mt: 2, color: "var(--cp-danger)" }}>
            {state.error}
          </Typography>
        )}

        <Box
          sx={{
            mt: 2,
            display: "grid",
            gap: 1.5,
            gridTemplateColumns: "repeat(auto-fill, minmax(min(100%, 260px), 1fr))",
          }}
        >
          {ips.map((ip) => (
            <IpCard key={ip} ip={ip} entry={results.find((entry) => entry.ip === ip)} waiting={running} />
          ))}
        </Box>

        <Typography variant="caption" color="text.secondary" className="cp-tabular" sx={{ display: "block", mt: 1.5 }}>
          {results.length} results · {asns} ASNs · {countries} countries · {isps} ISPs
        </Typography>
      </Box>
    </Card>
  );
}
