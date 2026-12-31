"use client";

import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Alert, Box, Button, Card, CircularProgress, IconButton, Stack, Tooltip, Typography } from "@mui/material";
import RefreshRounded from "@mui/icons-material/RefreshRounded";
import { DBIPQueryLister, getIPQueryServiceAPIPrefix } from "@/apis/ip-query";
import { DBMRTEntriesLister, getMRTEntryServiceAPIPrefix } from "@/apis/mrtProviders";
import { generateRandomTaskId } from "@/apis/random";
import { createTask, listRecentTasks, mergeRestoredTasks } from "@/apis/task-client";
import type { CreateTaskRequest } from "@/apis/task-request";
import type { Task, TaskError, TaskStatus } from "@/apis/task-types";
import type { RouteQueryType } from "@/apis/types";
import { Composer, type IpLookupRequest, type RouteLookupRequest } from "@/components/Composer";
import { IpLookupCard } from "@/components/IpLookupCard";
import { ProbeTaskCard } from "@/components/ProbeTaskCard";
import { RouteLookupCard } from "@/components/RouteLookupCard";
import { SiteFooter } from "@/components/SiteFooter";
import { SiteHeader } from "@/components/SiteHeader";

interface IpLookupItem {
  kind: "ip";
  id: string;
  at: number;
  ips: string[];
  providers: string[] | undefined;
}

interface RouteLookupItem {
  kind: "route";
  id: string;
  at: number;
  queryType: RouteQueryType;
  target: string;
}

type LookupItem = IpLookupItem | RouteLookupItem;

function localID(): string {
  return globalThis.crypto?.randomUUID?.() ?? generateRandomTaskId();
}

// One page: compose at the top, results below, newest first.
export default function Home() {
  const [tasks, setTasks] = useState<Task[]>([]);
  const [lookups, setLookups] = useState<LookupItem[]>([]);
  const [expandedId, setExpandedId] = useState<string | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string>();
  const [generation, setGeneration] = useState(0);
  const resultsRef = useRef<HTMLDivElement | null>(null);
  const ipQueryLister = useMemo(() => new DBIPQueryLister(getIPQueryServiceAPIPrefix()), []);
  const mrtEntriesLister = useMemo(() => new DBMRTEntriesLister(getMRTEntryServiceAPIPrefix()), []);

  useEffect(() => {
    const controller = new AbortController();
    listRecentTasks(50, controller.signal)
      .then((restored) => {
        setTasks((current) => mergeRestoredTasks(restored, current));
        setLoadError(undefined);
        // The most recent Task opens by default; older ones stay as one-line summaries.
        setExpandedId((current) => current ?? restored[0]?.task_id ?? null);
      })
      .catch((error: unknown) => {
        if (!controller.signal.aborted) {
          setLoadError(error instanceof Error ? error.message : String(error));
        }
      })
      .finally(() => {
        if (!controller.signal.aborted) setLoading(false);
      });
    return () => controller.abort();
  }, [generation]);

  const refresh = () => {
    setLoading(true);
    setGeneration((value) => value + 1);
  };

  const revealResults = useCallback(() => {
    resultsRef.current?.scrollIntoView({ behavior: "smooth", block: "start" });
  }, []);

  const handleCreate = useCallback(
    async (request: CreateTaskRequest, idempotencyKey: string) => {
      const created = await createTask(request, idempotencyKey);
      setTasks((current) => [created, ...current.filter((task) => task.task_id !== created.task_id)]);
      setExpandedId(created.task_id);
      revealResults();
    },
    [revealResults],
  );

  const addLookup = useCallback(
    (item: LookupItem) => {
      setLookups((current) => [item, ...current]);
      setExpandedId(item.id);
      revealResults();
    },
    [revealResults],
  );

  const handleIpLookup = useCallback(
    (request: IpLookupRequest) =>
      addLookup({
        kind: "ip",
        id: `ip-${localID()}`,
        at: Date.now(),
        ips: request.ips,
        providers: request.providers,
      }),
    [addLookup],
  );

  const handleRouteLookup = useCallback(
    (request: RouteLookupRequest) =>
      addLookup({
        kind: "route",
        id: `route-${localID()}`,
        at: Date.now(),
        queryType: request.queryType,
        target: request.target,
      }),
    [addLookup],
  );

  const toggle = (id: string) => setExpandedId((current) => (current === id ? null : id));
  const handleStatusChange = useCallback(
    (taskId: string, status: TaskStatus, revision: number, reason?: TaskError) => {
      setTasks((current) =>
        current.map((task) =>
          task.task_id === taskId && revision >= task.revision
            ? { ...task, status, status_reason: reason, revision }
            : task,
        ),
      );
    },
    [],
  );
  const sortedTasks = [...tasks].sort(
    (a, b) => (Date.parse(b.created_at) || 0) - (Date.parse(a.created_at) || 0),
  );
  const items = [
    ...sortedTasks.map((task) => ({
      id: task.task_id,
      at: Date.parse(task.created_at) || 0,
      node: (
        <ProbeTaskCard
          key={task.task_id}
          task={task}
          expanded={expandedId === task.task_id}
          onToggle={() => toggle(task.task_id)}
          onHide={() => setTasks((current) => current.filter((item) => item.task_id !== task.task_id))}
          onStatusChange={handleStatusChange}
        />
      ),
    })),
    ...lookups.map((item) => ({
      id: item.id,
      at: item.at,
      node:
        item.kind === "ip" ? (
          <IpLookupCard
            key={item.id}
            ips={item.ips}
            providers={item.providers}
            lister={ipQueryLister}
            expanded={expandedId === item.id}
            onToggle={() => toggle(item.id)}
            onRemove={() => setLookups((current) => current.filter((other) => other.id !== item.id))}
          />
        ) : (
          <RouteLookupCard
            key={item.id}
            queryType={item.queryType}
            target={item.target}
            lister={mrtEntriesLister}
            expanded={expandedId === item.id}
            onToggle={() => toggle(item.id)}
            onRemove={() => setLookups((current) => current.filter((other) => other.id !== item.id))}
          />
        ),
    })),
  ].sort((a, b) => b.at - a.at);

  return (
    <Box
      sx={{
        minHeight: "100vh",
        display: "flex",
        flexDirection: "column",
        backgroundColor: "var(--cp-page)",
      }}
    >
      <SiteHeader />
      <Box
        component="main"
        sx={{
          flex: 1,
          width: "100%",
          maxWidth: 1280,
          mx: "auto",
          px: { xs: 2, sm: 3 },
          py: { xs: 3, sm: 4 },
        }}
      >
        <Stack spacing={{ xs: 3, sm: 4 }}>
          <Composer
            onCreateProbe={handleCreate}
            onRunIpLookup={handleIpLookup}
            onRunRouteLookup={handleRouteLookup}
          />

          <Box ref={resultsRef} sx={{ scrollMarginTop: 72 }}>
            <Stack spacing={1.5}>
              <Stack direction="row" alignItems="center" justifyContent="space-between">
                <Typography component="h1" sx={{ fontSize: 15, fontWeight: 650, color: "var(--cp-text-2)" }}>
                  Results
                </Typography>
                {items.length > 0 && (
                  <Tooltip title="Refresh">
                    <span>
                      <IconButton aria-label="Refresh results" onClick={refresh} disabled={loading}>
                        <RefreshRounded fontSize="small" />
                      </IconButton>
                    </span>
                  </Tooltip>
                )}
              </Stack>

              {loadError && (
                <Alert
                  severity="error"
                  action={
                    <Button color="inherit" size="small" onClick={refresh}>
                      Retry
                    </Button>
                  }
                >
                  Could not restore recent tasks: {loadError}
                </Alert>
              )}
              {loading && items.length === 0 && (
                <Box sx={{ display: "grid", placeItems: "center", py: 6 }}>
                  <CircularProgress size={24} aria-label="Loading results" />
                </Box>
              )}
              {!loading && items.length === 0 && !loadError && (
                <Card
                  sx={{
                    p: { xs: 3, sm: 4 },
                    textAlign: "center",
                    borderStyle: "dashed",
                    backgroundColor: "transparent",
                  }}
                >
                  <Typography sx={{ fontWeight: 600 }}>Nothing here yet</Typography>
                  <Typography variant="body2" color="text.secondary" sx={{ mt: 0.5 }}>
                    Run a ping to compare latency across locations, or look up an IP address.
                  </Typography>
                </Card>
              )}
              {items.map((item) => item.node)}
            </Stack>
          </Box>
        </Stack>
      </Box>
      <SiteFooter />
    </Box>
  );
}
