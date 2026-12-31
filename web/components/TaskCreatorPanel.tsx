"use client";

import { useCallback, useMemo, useRef, useState } from "react";
import {
  Alert, Box, Button, Card, CardContent, MenuItem, Stack, TextField, Typography,
} from "@mui/material";
import { listSources } from "@/apis/task-client";
import {
  createTaskRequest, initialProbeTaskDraft, splitTargets, withProbeTransport,
  type CreateTaskRequest, type ProbeTaskDraft,
} from "@/apis/task-request";
import { defaultRouteQueryType, type PendingTask } from "@/apis/types";
import { generateRandomTaskId } from "@/apis/random";
import { DBMRTEntryProvidersLister, getMRTEntryServiceAPIPrefix } from "@/apis/mrtProviders";
import { DBIPQueryProvidersLister, getIPQueryServiceAPIPrefix } from "@/apis/ip-query";
import { IPQuerySourceSelector, MRTSourceSelector, SourcesSelector } from "@/components/sourceselector";
import { RouteQueryTaskPanel } from "@/components/RouteQueryTaskPanel";
import { IPQueryTaskPanel } from "@/components/IPQueryTaskPanel";
import { SiteName } from "@/components/sitename";

type CreatorMode = "ping" | "traceroute" | "route" | "ip-query";

function localID(): string {
  return globalThis.crypto?.randomUUID?.() ?? generateRandomTaskId();
}

export function TaskCreatorPanel(props: {
  onCreateProbe: (request: CreateTaskRequest, idempotencyKey: string) => Promise<void>;
  onRunUtility: (task: PendingTask) => void;
}) {
  const [mode, setMode] = useState<CreatorMode>("ping");
  const [probe, setProbe] = useState<ProbeTaskDraft>(initialProbeTaskDraft);
  const [utility, setUtility] = useState<PendingTask>({
    sources: [], targets: [], taskId: "", type: "route", routeQueryType: defaultRouteQueryType,
  });
  const [error, setError] = useState<string>();
  const [submitting, setSubmitting] = useState(false);
  const pendingCreate = useRef<{ body: string; key: string } | undefined>(undefined);
  const mrtProviders = useMemo(() => new DBMRTEntryProvidersLister(getMRTEntryServiceAPIPrefix()), []);
  const ipProviders = useMemo(() => new DBIPQueryProvidersLister(getIPQueryServiceAPIPrefix()), []);

  const getSources = useCallback(async () => {
    const sources = await listSources();
    return sources
      .filter((source) => source.capabilities.includes("ping") &&
        (probe.l4PacketType !== "udp" || source.capabilities.includes("udp")))
      .map((source) => ({
        key: source.node_name,
        label: source.node_name,
        iso3166alpha2: source.country_code,
        cityName: source.city,
        asn: source.asn,
        isp: source.isp,
      }));
  }, [probe.l4PacketType]);

  const changeMode = (next: CreatorMode) => {
    const wasProbe = mode === "ping" || mode === "traceroute";
    const nextIsProbe = next === "ping" || next === "traceroute";
    setMode(next);
    setError(undefined);
    if (nextIsProbe) {
      setProbe((current) => ({
        ...current, kind: next,
        targetsInput: wasProbe ? current.targetsInput : (utility.targetsInput || current.targetsInput),
      }));
    } else {
      setUtility((current) => ({
        ...current, type: next,
        sources: current.type === next ? current.sources : [],
        targetsInput: wasProbe ? probe.targetsInput : current.targetsInput,
      }));
    }
  };

  const submit = async () => {
    setError(undefined);
    if (mode === "ping" || mode === "traceroute") {
      let request: CreateTaskRequest;
      try {
        request = createTaskRequest({ ...probe, kind: mode });
      } catch (cause) {
        setError(cause instanceof Error ? cause.message : String(cause));
        return;
      }
      const body = JSON.stringify(request);
      if (pendingCreate.current?.body !== body) pendingCreate.current = { body, key: localID() };
      setSubmitting(true);
      try {
        await props.onCreateProbe(request, pendingCreate.current.key);
        // A later intentional click creates a new Task; a failed retry reuses the key.
        pendingCreate.current = undefined;
      } catch (cause) {
        setError(cause instanceof Error ? cause.message : String(cause));
      } finally {
        setSubmitting(false);
      }
      return;
    }

    const targets = splitTargets(utility.targetsInput ?? "");
    if (utility.sources.length === 0) return setError("Select at least one provider");
    if (mode === "ip-query" && targets.length === 0) return setError("Enter at least one IP address");
    if (mode === "route" && !utility.routeQueryTgt?.trim()) return setError("Enter a route query");
    props.onRunUtility({
      ...utility,
      type: mode,
      taskId: `utility-${localID()}`,
      targets: mode === "ip-query" ? targets : [],
      targetsInput: utility.targetsInput,
    });
  };

  const probeMode = mode === "ping" || mode === "traceroute";
  return (
    <Card>
      <CardContent>
        <Stack spacing={2}>
          <Stack direction={{ xs: "column", sm: "row" }} justifyContent="space-between" alignItems={{ sm: "center" }} spacing={1}>
            <Typography variant="h6"><SiteName /></Typography>
            <Typography variant="body2" color="text.secondary">
              {probeMode ? "Create a durable Hub Task" : "Run an independent query"}
            </Typography>
          </Stack>
          <Stack direction={{ xs: "column", md: "row" }} spacing={2} useFlexGap flexWrap="wrap">
            <TextField
              select label="Operation" value={mode} sx={{ minWidth: 180 }}
              onChange={(event) => changeMode(event.target.value as CreatorMode)}
            >
              <MenuItem value="ping">Ping</MenuItem>
              <MenuItem value="traceroute">Traceroute</MenuItem>
              <MenuItem value="ip-query">IP Query</MenuItem>
              {process.env["NEXT_PUBLIC_ENABLE_ROUTE_QUERY"] === "true" &&
                <MenuItem value="route">MRT Route Query</MenuItem>}
            </TextField>
            {probeMode && <>
              <TextField select label="Probe" value={probe.l4PacketType} sx={{ minWidth: 120 }}
                onChange={(event) => setProbe((current) => withProbeTransport(current, event.target.value as "icmp" | "udp"))}>
                <MenuItem value="icmp">ICMP</MenuItem><MenuItem value="udp">UDP</MenuItem>
              </TextField>
              <TextField select label="IP preference" value={probe.ipPreference} sx={{ minWidth: 150 }}
                onChange={(event) => setProbe((current) => ({ ...current, ipPreference: event.target.value as ProbeTaskDraft["ipPreference"] }))}>
                <MenuItem value="any">Any</MenuItem><MenuItem value="v4">IPv4</MenuItem><MenuItem value="v6">IPv6</MenuItem>
              </TextField>
            </>}
          </Stack>

          {probeMode ? <>
            <SourcesSelector value={probe.sources} getOptions={getSources}
              onChange={(sources) => setProbe((current) => ({ ...current, sources }))} />
            <TextField fullWidth multiline minRows={1} label={mode === "ping" ? "Targets" : "Targets (hostnames or IP addresses)"}
              placeholder="example.com, 192.0.2.1" value={probe.targetsInput}
              onChange={(event) => setProbe((current) => ({ ...current, targetsInput: event.target.value }))} />
            <Stack direction={{ xs: "column", sm: "row" }} spacing={2} useFlexGap flexWrap="wrap">
              <TextField type="number" label="Count" value={probe.count} helperText="1–1000; -1 is continuous"
                onChange={(event) => setProbe((current) => ({ ...current, count: event.target.value }))} />
              <TextField type="number" label="Interval (ms)" value={probe.intervalMS}
                onChange={(event) => setProbe((current) => ({ ...current, intervalMS: event.target.value }))} />
              <TextField type="number" label="Packet timeout (ms)" value={probe.packetTimeoutMS}
                onChange={(event) => setProbe((current) => ({ ...current, packetTimeoutMS: event.target.value }))} />
              {mode === "traceroute" && <>
                <TextField type="number" label="First TTL" value={probe.firstTTL}
                  onChange={(event) => setProbe((current) => ({ ...current, firstTTL: event.target.value }))} />
                <TextField type="number" label="Maximum hops" value={probe.maxHops}
                  onChange={(event) => setProbe((current) => ({ ...current, maxHops: event.target.value }))} />
              </>}
            </Stack>
          </> : <>
            {mode === "route" ? <MRTSourceSelector value={utility.sources} lister={mrtProviders}
              onChange={(sources) => setUtility((current) => ({ ...current, sources }))} /> :
              <IPQuerySourceSelector value={utility.sources} lister={ipProviders}
                onChange={(sources) => setUtility((current) => ({ ...current, sources }))} />}
            {mode === "route" ? <RouteQueryTaskPanel pendingTask={utility} setPendingTask={setUtility} /> :
              <IPQueryTaskPanel pendingTask={utility} setPendingTask={setUtility} />}
          </>}

          {error && <Alert severity="error">{error}</Alert>}
          <Box>
            <Button variant="contained" onClick={() => void submit()} disabled={submitting}>
              {submitting ? "Creating…" : probeMode ? "Create task" : "Run query"}
            </Button>
          </Box>
        </Stack>
      </CardContent>
    </Card>
  );
}
