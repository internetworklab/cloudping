"use client";

import { useEffect, useMemo, useRef, useState } from "react";
import {
  Alert,
  Box,
  Button,
  Card,
  CircularProgress,
  Collapse,
  Stack,
  TextField,
  Typography,
  useMediaQuery,
  useTheme,
} from "@mui/material";
import HubRounded from "@mui/icons-material/HubRounded";
import NetworkPingRounded from "@mui/icons-material/NetworkPingRounded";
import PlayArrowRounded from "@mui/icons-material/PlayArrowRounded";
import RouteRounded from "@mui/icons-material/RouteRounded";
import TravelExploreRounded from "@mui/icons-material/TravelExploreRounded";
import { useQuery } from "@tanstack/react-query";
import { isValid as isValidIP } from "ipaddr.js";
import { DBIPQueryProvidersLister, getIPQueryServiceAPIPrefix } from "@/apis/ip-query";
import { generateRandomTaskId } from "@/apis/random";
import { listSources } from "@/apis/task-client";
import { createTaskRequest, splitTargets, validateProbeTargets, type CreateTaskRequest } from "@/apis/task-request";
import { getQueryTypeLabel, getQueryTypeTextPlaceholder, RouteQueryType } from "@/apis/types";
import { OptionsPanel, OptionsTrigger, optionsSummary } from "@/components/AdvancedOptions";
import { Segmented, type SegmentOption } from "@/components/Segmented";
import { SourcePicker } from "@/components/SourcePicker";
import { fontMono } from "@/design/theme";
import { defaultDraft, loadDraft, saveDraft, type ComposerDraft, type Tool } from "@/lib/draft";
import { countLabel } from "@/lib/format";
import { routeQueryEnabled } from "@/lib/site";
import { resolveSourceSelection } from "@/lib/sources";

// The Task API rejects more than 256 source/target cells.
const MAX_CELLS = 256;

export interface IpLookupRequest {
  ips: string[];
  providers: string[] | undefined;
}

export interface RouteLookupRequest {
  queryType: RouteQueryType;
  target: string;
}

const toolOptions: SegmentOption<Tool>[] = [
  { value: "ping", label: "Ping", icon: <NetworkPingRounded /> },
  { value: "traceroute", label: "Traceroute", icon: <RouteRounded /> },
  { value: "ip", label: "IP lookup", icon: <TravelExploreRounded /> },
  ...(routeQueryEnabled ? [{ value: "route" as const, label: "BGP routes", icon: <HubRounded /> }] : []),
];

const routeTypeOptions: SegmentOption<RouteQueryType>[] = Object.values(RouteQueryType).map((value) => ({
  value,
  label: getQueryTypeLabel(value),
}));

function localID(): string {
  return globalThis.crypto?.randomUUID?.() ?? generateRandomTaskId();
}

export function Composer(props: {
  onCreateProbe: (request: CreateTaskRequest, idempotencyKey: string) => Promise<void>;
  onRunIpLookup: (request: IpLookupRequest) => void;
  onRunRouteLookup: (request: RouteLookupRequest) => void;
  /** Replaces the draft stored in this browser. Omit it to restore that draft after mount. */
  initialDraft?: ComposerDraft;
}) {
  const [draft, setDraft] = useState<ComposerDraft>(props.initialDraft ?? defaultDraft);
  const [hydrated, setHydrated] = useState(false);
  const [targets, setTargets] = useState("");
  const [optionsOpen, setOptionsOpen] = useState(false);
  const [targetError, setTargetError] = useState<string>();
  const [formError, setFormError] = useState<string>();
  const [submitting, setSubmitting] = useState(false);
  const pendingCreate = useRef<{ body: string; key: string } | undefined>(undefined);
  const theme = useTheme();
  const compact = useMediaQuery(theme.breakpoints.down("sm"));

  // The first render matches the server; the stored draft applies after mount.
  useEffect(() => {
    if (!props.initialDraft) setDraft(loadDraft());
    setHydrated(true);
    // Only the first mount restores the stored draft.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);
  useEffect(() => {
    if (hydrated && !props.initialDraft) saveDraft(draft);
  }, [draft, hydrated, props.initialDraft]);

  const tool: Tool = draft.tool === "route" && !routeQueryEnabled ? "ping" : draft.tool;
  const isProbe = tool === "ping" || tool === "traceroute";

  const sourcesQuery = useQuery({ queryKey: ["sources"], queryFn: () => listSources(), staleTime: 60_000 });
  const probeLabel = tool === "traceroute" ? "Traceroute" : "Ping";
  const parsedTargets = useMemo(() => splitTargets(targets), [targets]);
  const maxSources = Math.max(1, Math.floor(MAX_CELLS / Math.max(1, parsedTargets.length)));
  // An explicit selection is only narrowed by a protocol switch, never widened to every location.
  const selection = useMemo(
    () => resolveSourceSelection(sourcesQuery.data ?? [], draft.sources, draft.options.protocol, probeLabel, maxSources),
    [sourcesQuery.data, draft.sources, draft.options.protocol, probeLabel, maxSources],
  );
  const capable = selection.capable;
  const selectedSources = selection.selected;
  const locationsLoaded = sourcesQuery.isSuccess;

  const ipProvidersLister = useMemo(() => new DBIPQueryProvidersLister(getIPQueryServiceAPIPrefix()), []);
  const providersQuery = useQuery({
    queryKey: ["ip-providers"],
    queryFn: async () => (await ipProvidersLister.getIPQueryProviders()).data ?? [],
    enabled: tool === "ip",
    staleTime: 300_000,
  });
  const providers = providersQuery.data ?? [];
  const provider = draft.ipProviders?.find((name) => providers.includes(name)) ?? providers[0] ?? "";

  const setTool = (next: Tool) => {
    setDraft((current) => ({
      ...current,
      tool: next,
      options: next === "traceroute" && current.options.protocol === "tcp"
        ? { ...current.options, protocol: "icmp" }
        : current.options,
    }));
    setTargetError(undefined);
    setFormError(undefined);
  };

  const tcpPing = tool === "ping" && draft.options.protocol === "tcp";
  const locationProblem = sourcesQuery.isError
    ? "Could not load locations. Try again in a moment."
    : locationsLoaded && selection.problem
      ? selection.problem.message
      : "Select at least one location";
  // A protocol switch that leaves nothing to run from is stated before the user presses Run.
  const protocolHint = locationsLoaded && (selection.problem?.reason === "none-capable" || selection.problem?.reason === "selection-lost")
    ? selection.problem.message
    : undefined;
  const picks =
    tool === "ip"
      ? ["1.1.1.1", "8.8.8.8", "9.9.9.9"]
      : tool === "route"
        ? []
        : tcpPing
          ? ["example.com:443", "1.1.1.1:443", "[2001:db8::1]:443"]
          : ["1.1.1.1", "8.8.8.8", "example.com"];
  const applyPick = (value: string) => {
    setTargetError(undefined);
    if (tool === "traceroute") {
      setTargets(value);
      return;
    }
    setTargets(parsedTargets.includes(value) ? targets : [...parsedTargets, value].join(", "));
  };

  const submit = async () => {
    setTargetError(undefined);
    setFormError(undefined);
    if (parsedTargets.length === 0) {
      setTargetError(tool === "ip" ? "Enter at least one IP address" : "Enter at least one target");
      return;
    }
    if (tool === "traceroute" && parsedTargets.length !== 1) {
      setTargetError("Traceroute takes a single target");
      return;
    }
    if (tool === "ip") {
      const invalid = parsedTargets.find((value) => !isValidIP(value));
      if (invalid) {
        setTargetError(`“${invalid}” is not an IP address`);
        return;
      }
      props.onRunIpLookup({ ips: parsedTargets, providers: provider ? [provider] : undefined });
      setTargets("");
      return;
    }
    if (tool === "route") {
      props.onRunRouteLookup({ queryType: draft.routeType, target: targets.trim() });
      setTargets("");
      return;
    }
    try {
      validateProbeTargets(parsedTargets, tool, draft.options.protocol);
    } catch (cause) {
      setTargetError(cause instanceof Error ? cause.message : String(cause));
      return;
    }
    if (selectedSources.length === 0) {
      setFormError(locationProblem);
      return;
    }
    let request: CreateTaskRequest;
    try {
      request = createTaskRequest({
        kind: tool,
        sources: selectedSources,
        targetsInput: targets,
        count: draft.options.continuous ? "-1" : draft.options.count,
        intervalMS: draft.options.intervalMS,
        packetTimeoutMS: draft.options.timeoutMS,
        l4PacketType: draft.options.protocol,
        ipPreference: draft.options.ipVersion,
        firstTTL: draft.options.firstTTL,
        maxHops: draft.options.maxHops,
      });
    } catch (cause) {
      setFormError(cause instanceof Error ? cause.message : String(cause));
      return;
    }
    const body = JSON.stringify(request);
    if (pendingCreate.current?.body !== body) pendingCreate.current = { body, key: localID() };
    setSubmitting(true);
    try {
      await props.onCreateProbe(request, pendingCreate.current.key);
      // A later intentional run creates a new Task; a failed retry reuses the key.
      pendingCreate.current = undefined;
      setTargets("");
    } catch (cause) {
      setFormError(cause instanceof Error ? cause.message : String(cause));
    } finally {
      setSubmitting(false);
    }
  };

  const targetLabel =
    tool === "ip" ? "IP addresses" : tool === "route" ? getQueryTypeLabel(draft.routeType) : tcpPing ? "To (host:port)" : "To";
  const placeholder =
    tool === "ip"
      ? "1.1.1.1, 8.8.8.8"
      : tool === "route"
        ? getQueryTypeTextPlaceholder(draft.routeType)
        : tool === "traceroute"
          ? "example.com"
          : tcpPing
            ? "example.com:443, [2001:db8::1]:443"
          : "example.com, 1.1.1.1";
  const runLabel =
    tool === "ping" || tool === "traceroute" ? "Run" : tool === "ip" ? "Go" : "Search";
  const capped = selection.capped;

  return (
    <Card component="section" aria-label="Create a measurement" sx={{ p: { xs: 2, sm: 2.5 } }}>
      <Stack spacing={2}>
        <Box sx={{ alignSelf: "flex-start", maxWidth: "100%" }}>
          <Segmented
            ariaLabel="Tool"
            options={toolOptions}
            value={tool}
            onChange={setTool}
            fullWidth={compact}
          />
        </Box>

        <Box>
          <Typography
            component="label"
            htmlFor="cp-target"
            variant="caption"
            sx={{ display: "block", mb: 0.75, color: "var(--cp-text-2)", fontWeight: 600 }}
          >
            {targetLabel}
          </Typography>
          <TextField
            id="cp-target"
            fullWidth
            value={targets}
            placeholder={placeholder}
            error={Boolean(targetError)}
            onChange={(event) => {
              setTargets(event.target.value);
              if (targetError) setTargetError(undefined);
            }}
            onKeyDown={(event) => {
              if (event.key === "Enter") {
                event.preventDefault();
                void submit();
              }
            }}
            slotProps={{
              htmlInput: {
                autoComplete: "off",
                autoCapitalize: "off",
                autoCorrect: "off",
                spellCheck: false,
                enterKeyHint: "go",
                sx: { fontSize: 16 },
              },
            }}
          />
          <Stack direction="row" spacing={1} alignItems="center" flexWrap="wrap" useFlexGap sx={{ mt: 1, minHeight: 26 }}>
            {targetError ? (
              <Typography role="alert" variant="caption" sx={{ color: "var(--cp-danger)" }}>
                {targetError}
              </Typography>
            ) : (
              <>
                {tcpPing && (
                  <Typography variant="caption" color="text.secondary">
                    Use host:port; bracket IPv6 as [IPv6]:port.
                  </Typography>
                )}
                {picks.length > 0 && (
                  <>
                    <Typography variant="caption" color="text.secondary">
                      Try
                    </Typography>
                    {picks.map((pick) => (
                      <Button
                        key={pick}
                        size="small"
                        variant="text"
                        onClick={() => applyPick(pick)}
                        sx={{ minHeight: 26, px: 1, py: 0, fontFamily: fontMono, fontSize: 12.5, color: "var(--cp-accent)" }}
                      >
                        {pick}
                      </Button>
                    ))}
                  </>
                )}
              </>
            )}
          </Stack>
        </Box>

        <Stack direction={{ xs: "column", sm: "row" }} spacing={1.5} alignItems={{ xs: "flex-start", sm: "center" }}>
          {isProbe && (
            <SourcePicker
              sources={capable}
              selected={selectedSources}
              loading={sourcesQuery.isLoading}
              error={sourcesQuery.isError ? (sourcesQuery.error instanceof Error ? sourcesQuery.error.message : "Could not load locations") : undefined}
              emptyText={locationsLoaded && selection.problem?.reason === "none-capable" ? `${selection.problem.message}.` : undefined}
              onChange={(sources) => {
                setFormError(undefined);
                setDraft((current) => ({ ...current, sources }));
              }}
            />
          )}
          {isProbe && (
            <OptionsTrigger
              summary={optionsSummary(draft.options, tool === "traceroute")}
              open={optionsOpen}
              onToggle={() => setOptionsOpen((open) => !open)}
            />
          )}
          {tool === "ip" && providers.length > 1 && (
            <Segmented
              ariaLabel="IP information provider"
              size="sm"
              options={providers.map((name) => ({ value: name, label: name }))}
              value={provider}
              onChange={(name) => setDraft((current) => ({ ...current, ipProviders: [name] }))}
            />
          )}
          {tool === "route" && (
            <Segmented
              ariaLabel="Route query type"
              size="sm"
              options={routeTypeOptions}
              value={draft.routeType}
              onChange={(routeType) => setDraft((current) => ({ ...current, routeType }))}
            />
          )}
          <Box sx={{ flex: 1 }} />
          <Button
            variant="contained"
            size="large"
            fullWidth={compact}
            disabled={submitting}
            onClick={() => void submit()}
            startIcon={submitting ? <CircularProgress size={16} color="inherit" /> : <PlayArrowRounded />}
          >
            {runLabel}
          </Button>
        </Stack>

        {capped && (
          <Typography variant="caption" color="text.secondary">
            Using the first {countLabel(selectedSources.length, "location")} to stay within the {MAX_CELLS}-cell limit. Pick specific locations to change this.
          </Typography>
        )}

        {protocolHint && (
          <Typography role="status" variant="caption" sx={{ color: "var(--cp-warning)" }}>
            {protocolHint}
          </Typography>
        )}

        <Collapse in={optionsOpen && isProbe} unmountOnExit>
          <Box sx={{ pt: 2, borderTop: "1px solid var(--cp-border)" }}>
            <OptionsPanel
              options={draft.options}
              traceroute={tool === "traceroute"}
              onChange={(options) => {
                setTargetError(undefined);
                setFormError(undefined);
                setDraft((current) => ({ ...current, options }));
              }}
            />
          </Box>
        </Collapse>

        {formError && (
          <Alert severity="error" onClose={() => setFormError(undefined)}>
            {formError}
          </Alert>
        )}
      </Stack>
    </Card>
  );
}
