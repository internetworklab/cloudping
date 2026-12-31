"use client";

import { useCallback, useEffect, useMemo, useState } from "react";
import { Alert, Box, Button, CircularProgress, Stack, Typography } from "@mui/material";
import { createTask, listRecentTasks, mergeRestoredTasks } from "@/apis/task-client";
import type { CreateTaskRequest } from "@/apis/task-request";
import type { Task } from "@/apis/task-types";
import type { PendingTask } from "@/apis/types";
import { DBMRTEntriesLister, getMRTEntryServiceAPIPrefix } from "@/apis/mrtProviders";
import { DBIPQueryLister, getIPQueryServiceAPIPrefix } from "@/apis/ip-query";
import { HeaderBar } from "@/components/HeaderBar";
import { TaskCreatorPanel } from "@/components/TaskCreatorPanel";
import { TaskResultCard } from "@/components/TaskResultCard";
import { RouteQueryResultDisplay } from "@/components/RouteQueryResultDisplay";
import { IPQueryResultDisplay } from "@/components/IPQueryResultDisplay";

export default function Home() {
  const [tasks, setTasks] = useState<Task[]>([]);
  const [utilityTasks, setUtilityTasks] = useState<PendingTask[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string>();
  const [generation, setGeneration] = useState(0);
  const mrtEntriesLister = useMemo(() => new DBMRTEntriesLister(getMRTEntryServiceAPIPrefix()), []);
  const ipQueryLister = useMemo(() => new DBIPQueryLister(getIPQueryServiceAPIPrefix()), []);

  useEffect(() => {
    const controller = new AbortController();
    listRecentTasks(50, controller.signal).then((restored) => {
      setTasks((current) => mergeRestoredTasks(restored, current));
      setLoadError(undefined);
    }).catch((error: unknown) => {
      if (!controller.signal.aborted) setLoadError(error instanceof Error ? error.message : String(error));
    }).finally(() => {
      if (!controller.signal.aborted) setLoading(false);
    });
    return () => controller.abort();
  }, [generation]);

  const handleCreate = useCallback(async (request: CreateTaskRequest, idempotencyKey: string) => {
    const created = await createTask(request, idempotencyKey);
    setTasks((current) => [created, ...current.filter((task) => task.task_id !== created.task_id)]);
  }, []);

  return (
    <Box>
      <HeaderBar />
      <Box component="main" sx={{ maxWidth: 1800, mx: "auto", px: { xs: 1, md: 3 }, pt: 12, pb: 6 }}>
        <Stack spacing={2}>
          <TaskCreatorPanel onCreateProbe={handleCreate}
            onRunUtility={(task) => setUtilityTasks((current) => [task, ...current])} />
          <Stack direction="row" alignItems="center" justifyContent="space-between">
            <Typography variant="h6">Recent Ping & Traceroute Tasks</Typography>
            <Button size="small" onClick={() => { setLoading(true); setGeneration((value) => value + 1); }}>Refresh</Button>
          </Stack>
          {loadError && <Alert severity="error" action={<Button color="inherit" onClick={() => setGeneration((value) => value + 1)}>Retry</Button>}>
            Could not restore recent tasks: {loadError}
          </Alert>}
          {loading && <Box textAlign="center"><CircularProgress aria-label="Loading recent tasks" /></Box>}
          {!loading && tasks.length === 0 && !loadError &&
            <Typography color="text.secondary">No recent Ping or Traceroute Tasks for this account.</Typography>}
          {tasks.map((task) => <TaskResultCard key={task.task_id} task={task}
            onHide={() => setTasks((current) => current.filter((item) => item.task_id !== task.task_id))} />)}
          {utilityTasks.map((task) => task.type === "route" ?
            <RouteQueryResultDisplay key={task.taskId} task={task} mrtEntriesLister={mrtEntriesLister}
              onDeleted={() => setUtilityTasks((current) => current.filter((item) => item.taskId !== task.taskId))} /> :
            <IPQueryResultDisplay key={task.taskId} task={task} ipQueryLister={ipQueryLister}
              onDeleted={() => setUtilityTasks((current) => current.filter((item) => item.taskId !== task.taskId))} />)}
        </Stack>
      </Box>
    </Box>
  );
}
