"use client";

import { useMemo, useState } from "react";
import { Box, Button, ButtonBase, Card, Collapse, IconButton, Stack, Tooltip, Typography } from "@mui/material";
import CloseRounded from "@mui/icons-material/CloseRounded";
import ExpandLessRounded from "@mui/icons-material/ExpandLessRounded";
import ExpandMoreRounded from "@mui/icons-material/ExpandMoreRounded";
import HubRounded from "@mui/icons-material/HubRounded";
import { useQuery } from "@tanstack/react-query";
import {
  DBMRTEntryProvidersLister,
  getMRTEntryServiceAPIPrefix,
  ProviderStatus,
  useMRTEntriesReadByProvider,
  type MRTEntriesLister,
  type MRTEntry,
  type ResumableResponseStreamEvent,
} from "@/apis/mrtProviders";
import { getQueryTypeLabel, type RouteQueryType } from "@/apis/types";
import { Segmented } from "@/components/Segmented";

function asnColor(asn: number): string {
  return `var(--cp-asn-${(Math.abs(asn) % 8) + 1})`;
}

function AsnChip(props: { asn: number; prefix?: string }) {
  const color = asnColor(props.asn);
  return (
    <Box
      component="span"
      className="cp-mono"
      sx={{
        display: "inline-flex",
        alignItems: "center",
        height: 22,
        px: 0.75,
        borderRadius: "6px",
        fontSize: 12,
        fontWeight: 600,
        whiteSpace: "nowrap",
        color,
        backgroundColor: `color-mix(in srgb, ${color} 14%, transparent)`,
        boxShadow: `inset 0 0 0 1px color-mix(in srgb, ${color} 36%, transparent)`,
      }}
    >
      {props.prefix ? `${props.prefix} ` : ""}AS{props.asn}
    </Box>
  );
}

function ValueChip({ value }: { value: string }) {
  return (
    <Box
      component="span"
      className="cp-mono"
      sx={{
        display: "inline-flex",
        alignItems: "center",
        height: 22,
        px: 0.75,
        borderRadius: "6px",
        fontSize: 12,
        backgroundColor: "var(--cp-surface-2)",
        color: "var(--cp-text-2)",
      }}
    >
      {value}
    </Box>
  );
}

function formatCommunity(value: number): string {
  return `${(value >>> 16) & 0xffff}:${value & 0xffff}`;
}

function formatLargeCommunity(value: [number, number, number]): string {
  return value.join(":");
}

function formatExtendedCommunity(value: number): string {
  return `0x${value.toString(16).toUpperCase().padStart(16, "0")}`;
}

function Detail(props: { label: string; children: React.ReactNode }) {
  return (
    <Box sx={{ display: "contents" }}>
      <Typography variant="caption" color="text.secondary">
        {props.label}
      </Typography>
      <Box sx={{ minWidth: 0 }}>{props.children}</Box>
    </Box>
  );
}

function RouteEntryCard({ entry }: { entry: MRTEntry }) {
  const [open, setOpen] = useState(false);
  const communities = entry.Communities ?? [];
  const large = entry.LargeCommunities ?? [];
  const extended = entry.ExtendedCommunities ?? [];
  const hasDetails = Boolean(entry.Peer || entry.NextHop || communities.length || large.length || extended.length);
  return (
    <Box sx={{ border: "1px solid var(--cp-border)", borderRadius: "12px", "&:hover": { borderColor: "var(--cp-border-strong)" } }}>
      <Box sx={{ px: 2, py: 1.5 }}>
        <Stack direction="row" spacing={1} alignItems="center" flexWrap="wrap" useFlexGap>
          <Typography className="cp-mono" sx={{ fontSize: 14, fontWeight: 650, overflowWrap: "anywhere" }}>
            {entry.Prefix}
          </Typography>
          {entry.PeerAS !== undefined && <AsnChip asn={entry.PeerAS} prefix="peer" />}
          <Box sx={{ flex: 1 }} />
          {hasDetails && (
            <IconButton
              size="small"
              aria-label={open ? "Hide details" : "Show details"}
              aria-expanded={open}
              onClick={() => setOpen((value) => !value)}
            >
              {open ? <ExpandLessRounded fontSize="small" /> : <ExpandMoreRounded fontSize="small" />}
            </IconButton>
          )}
        </Stack>
        {entry.ASPath && entry.ASPath.length > 0 && (
          <Stack direction="row" spacing={0.75} alignItems="center" flexWrap="wrap" useFlexGap sx={{ mt: 1 }}>
            {entry.ASPath.map((asn, index) => (
              <AsnChip key={`${asn}-${index}`} asn={asn} />
            ))}
          </Stack>
        )}
      </Box>
      <Collapse in={open}>
        <Box
          sx={{
            px: 2,
            py: 1.5,
            borderTop: "1px solid var(--cp-border)",
            display: "grid",
            gridTemplateColumns: "auto minmax(0, 1fr)",
            gap: 1,
            columnGap: 2,
            alignItems: "baseline",
          }}
        >
          {entry.Peer && (
            <Detail label="Peer">
              <Typography className="cp-mono" sx={{ fontSize: 13, overflowWrap: "anywhere" }}>
                {entry.Peer}
              </Typography>
            </Detail>
          )}
          {entry.NextHop && (
            <Detail label="Next hop">
              <Typography className="cp-mono" sx={{ fontSize: 13, overflowWrap: "anywhere" }}>
                {entry.NextHop}
              </Typography>
            </Detail>
          )}
          {communities.length > 0 && (
            <Detail label="Communities">
              <Stack direction="row" spacing={0.5} flexWrap="wrap" useFlexGap>
                {communities.map((value, index) => (
                  <ValueChip key={index} value={formatCommunity(value)} />
                ))}
              </Stack>
            </Detail>
          )}
          {large.length > 0 && (
            <Detail label="Large communities">
              <Stack direction="row" spacing={0.5} flexWrap="wrap" useFlexGap>
                {large.map((value, index) => (
                  <ValueChip key={index} value={formatLargeCommunity(value)} />
                ))}
              </Stack>
            </Detail>
          )}
          {extended.length > 0 && (
            <Detail label="Extended communities">
              <Stack direction="row" spacing={0.5} flexWrap="wrap" useFlexGap>
                {extended.map((value, index) => (
                  <ValueChip key={index} value={formatExtendedCommunity(value)} />
                ))}
              </Stack>
            </Detail>
          )}
        </Box>
      </Collapse>
    </Box>
  );
}

// BGP route lookup over MRT data. The entry point is hidden unless
// NEXT_PUBLIC_ENABLE_ROUTE_QUERY is set; every ready provider is queried.
export function RouteLookupCard(props: {
  queryType: RouteQueryType;
  target: string;
  lister: MRTEntriesLister;
  expanded: boolean;
  onToggle: () => void;
  onRemove: () => void;
}) {
  const { queryType, target, lister, expanded, onToggle, onRemove } = props;
  const [generation, setGeneration] = useState(0);
  const [preferred, setPreferred] = useState<string>();
  const [loadedPages, setLoadedPages] = useState<Record<string, ResumableResponseStreamEvent[][]>>({});
  const providersLister = useMemo(() => new DBMRTEntryProvidersLister(getMRTEntryServiceAPIPrefix()), []);
  const providersQuery = useQuery({
    queryKey: ["mrt-providers"],
    queryFn: async () => (await providersLister.getMRTEntriesProviders()).data ?? [],
    enabled: expanded,
    staleTime: 300_000,
  });
  const providers = useMemo(
    () => (providersQuery.data ?? []).filter((provider) => provider.Status === ProviderStatus.Ready).map((provider) => provider.Name),
    [providersQuery.data],
  );
  const { providerMap, loadMore } = useMRTEntriesReadByProvider(
    lister,
    providers,
    queryType,
    expanded ? target : "",
    generation,
  );
  const active = preferred && providers.includes(preferred) ? preferred : (providers[0] ?? "");
  const state = providerMap[active];
  const entries = useMemo(() => {
    const previous = (loadedPages[active] ?? [])
      .flat()
      .map((event) => event.data?.Data)
      .filter((entry): entry is MRTEntry => entry != null);
    return [...previous, ...(state?.entries ?? [])];
  }, [loadedPages, active, state?.entries]);
  const running = state?.isRunning ?? false;
  const stats = useMemo(() => {
    const origins = new Set<number>();
    const peers = new Set<number>();
    let shortest = Number.POSITIVE_INFINITY;
    let longest = 0;
    for (const entry of entries) {
      if (entry.ASPath && entry.ASPath.length > 0) {
        origins.add(entry.ASPath[entry.ASPath.length - 1]);
        shortest = Math.min(shortest, entry.ASPath.length);
        longest = Math.max(longest, entry.ASPath.length);
      }
      if (entry.PeerAS !== undefined) peers.add(entry.PeerAS);
    }
    return { count: entries.length, origins: origins.size, peers: peers.size, shortest, longest };
  }, [entries]);
  const label = getQueryTypeLabel(queryType);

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
            <HubRounded sx={{ fontSize: 18 }} />
          </Box>
          <Box sx={{ minWidth: 0, flex: 1 }}>
            <Typography sx={{ fontWeight: 600 }}>BGP routes</Typography>
            <Typography variant="body2" color="text.secondary" noWrap className="cp-mono" sx={{ fontSize: 12.5, mt: 0.25 }}>
              {label}: {target}
            </Typography>
          </Box>
          <ExpandMoreRounded sx={{ color: "var(--cp-text-3)" }} />
        </ButtonBase>
      </Card>
    );
  }

  return (
    <Card component="article" aria-label="BGP route lookup">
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
            <HubRounded sx={{ fontSize: 18 }} />
          </Box>
          <Box sx={{ minWidth: 0, flex: 1 }}>
            <Stack direction="row" spacing={1} alignItems="center">
              <Typography sx={{ fontSize: 15, fontWeight: 650 }}>BGP routes</Typography>
              <Typography variant="caption" color="text.secondary">
                {providersQuery.isLoading ? "loading providers…" : running ? "searching…" : "done"}
              </Typography>
            </Stack>
            <Typography className="cp-mono" sx={{ mt: 0.5, fontSize: 13, overflowWrap: "anywhere" }}>
              {label}: {target}
            </Typography>
          </Box>
          <Button
            size="small"
            onClick={() => {
              setLoadedPages({});
              setGeneration((value) => value + 1);
            }}
          >
            Retry
          </Button>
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

        {providers.length > 1 && (
          <Box sx={{ mt: 2 }}>
            <Segmented
              ariaLabel="MRT data provider"
              size="sm"
              options={providers.map((name) => ({ value: name, label: name }))}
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

        <Typography variant="caption" color="text.secondary" className="cp-tabular" sx={{ display: "block", mt: 2 }}>
          {stats.count} routes · {stats.origins} origin ASNs · {stats.peers} peer ASNs
          {stats.count > 0 ? ` · path length ${stats.shortest}–${stats.longest}` : ""}
        </Typography>

        <Stack spacing={1.25} sx={{ mt: 1.5 }}>
          {entries.map((entry, index) => (
            <RouteEntryCard key={`${entry.Prefix}:${index}`} entry={entry} />
          ))}
          {!running && entries.length === 0 && !state?.error && (
            <Typography variant="body2" color="text.secondary" sx={{ py: 3, textAlign: "center" }}>
              {providersQuery.isLoading ? "Loading providers…" : providers.length === 0 ? "No route data providers are available." : "No routes matched."}
            </Typography>
          )}
          {state?.cursorId && !running && (
            <Button
              variant="outlined"
              onClick={() => {
                setLoadedPages((previous) => ({
                  ...previous,
                  [active]: [...(previous[active] ?? []), state.pageEvents],
                }));
                loadMore(active);
              }}
              sx={{ alignSelf: "center" }}
            >
              Load more
            </Button>
          )}
        </Stack>
      </Box>
    </Card>
  );
}
