"use client";

import {
  Box,
  Card,
  Typography,
  CardContent,
  TextField,
  Button,
  FormControlLabel,
  RadioGroup,
  Radio,
  FormControl,
  FormLabel,
} from "@mui/material";
import {
  DNSProbePlan,
  expandDNSProbePlan,
  PendingTask,
  HTTPTarget,
  defaultHTTPProto,
  defaultIPPref,
} from "@/apis/types";
import { generateRandomTaskId } from "@/apis/random";
import { SiteName } from "@/components/sitename";
import {
  DNSProbeTaskPanel,
  DNSProbeTransportSelect,
} from "@/components/DNSProbeOptions";
import { PingTaskSourceSelector } from "@/components/PingTaskSourceSelector";
import { PingTaskDefaultTransportOptionsPanel } from "@/components/PingTaskTransportOptions";
import { dedup } from "@/apis/utils";
import {
  Fragment,
  useState,
  Dispatch,
  SetStateAction,
  useTransition,
} from "react";
import { TaskConfirmDialog } from "@/components/taskconfirm";
import {
  HTTPProbeTaskPanel,
  HTTPProbeTransportSelect,
} from "./HTTPProbeTransportSelect";
import { defaultResolver } from "@/apis/resolver";
import { useAddressClassify } from "@/apis/useAddressClassify";
import { NetworkDescriptor } from "@/apis/nwdesc";
import { RouteQueryTaskPanel } from "./RouteQueryTaskPanel";
import { IPQueryTaskPanel } from "./IPQueryTaskPanel";

function TaskTypeSelector(props: {
  pendingTask: PendingTask;
  setPendingTask: Dispatch<SetStateAction<PendingTask>>;
}) {
  const { pendingTask, setPendingTask } = props;
  return (
    <FormControl>
      <FormLabel>Task Type</FormLabel>
      <RadioGroup
        value={pendingTask.type}
        onChange={(e) =>
          setPendingTask((prev) => ({
            ...prev,
            type: e.target.value as "ping" | "traceroute",
            pmtu:
              e.target.value === "ping" || e.target.value === "tcpping"
                ? false
                : prev.pmtu,
            useUDP: e.target.value === "tcpping" ? false : prev.useUDP,
          }))
        }
        row
      >
        <FormControlLabel value="ping" control={<Radio />} label="Ping" />
        <FormControlLabel
          value="traceroute"
          control={<Radio />}
          label="Traceroute"
        />
        <FormControlLabel
          value="tcpping"
          control={<Radio />}
          label="TCP Ping"
        />
        <FormControlLabel value="dns" control={<Radio />} label="DNS" />
        <FormControlLabel value="http" control={<Radio />} label="HTTP" />
        {process.env["NEXT_PUBLIC_ENABLE_ROUTE_QUERY"] === "true" && (
          <FormControlLabel value="route" control={<Radio />} label="Route" />
        )}
        <FormControlLabel value="ip-query" control={<Radio />} label="IP" />
      </RadioGroup>
    </FormControl>
  );
}

function DefaultTaskTargetInput(props: {
  pendingTask: PendingTask;
  setPendingTask: Dispatch<SetStateAction<PendingTask>>;
}) {
  const { pendingTask, setPendingTask } = props;
  const targetsInput = pendingTask.targetsInput ?? "";
  const setTargetsInput = (v: string) => {
    setPendingTask((prev) => ({ ...prev, targetsInput: v }));
  };
  const taskType = pendingTask.type;
  const { domainDescriptors, routes, matchedRouteIds, matchedDomainIds } =
    useAddressClassify(targetsInput);

  const domainMatch = domainDescriptors.find((d) => matchedDomainIds.has(d.id));
  const routeMatch = routes.find(
    (r) => r.value && matchedRouteIds.has((r.value as NetworkDescriptor).id),
  );

  const specialTargetLabel = domainMatch
    ? domainMatch.name
    : routeMatch
      ? (routeMatch.value as NetworkDescriptor).name
      : "";

  return (
    <TextField
      variant="standard"
      placeholder={
        taskType === "ping"
          ? "Targets, separated by comma"
          : taskType === "tcpping"
            ? 'Specify a single target, in the format of <host>:<port>", e.g. 192.168.1.1:80, or cloudflare.com:443'
            : "Specify a single target"
      }
      fullWidth
      label={
        taskType === "ping"
          ? "Targets"
          : specialTargetLabel
            ? `${specialTargetLabel} Target`
            : "Target"
      }
      value={targetsInput}
      onChange={(e) => setTargetsInput(e.target.value)}
    />
  );
}

async function justSleep(ms: number): Promise<void> {
  return new Promise((res) => setTimeout(() => res(), ms));
}

function parseNameMap(csvInput: string): Record<string, string> {
  const serverNameMap: Record<string, string> = {};
  if (typeof csvInput === "string" && csvInput.length > 0) {
    const words = csvInput
      .split(",")
      .map((x) => x.trim())
      .filter((x) => x.length > 0);
    for (const word of words) {
      const idx = word.indexOf("=");
      if (idx > 0 && idx < word.length - 1) {
        const key = word.slice(0, idx).trim();
        const value = word.slice(idx + 1).trim();
        if (key.length > 0 && value.length > 0) {
          serverNameMap[key] = value;
        }
      }
    }
  }
  return serverNameMap;
}

function expandDNSProbeTask(prev: PendingTask): Promise<PendingTask> {
  // it's safe to expand dnsProbePlan EVEN the user is not initiating a dns probe task,
  // because there's a 'type' field in the PendingTask struct type.
  // same, it's also safe to expand other probe plans, for example, to also expand HTTP probe plans.

  let serverNameMap: Record<string, string> = {};
  if (prev.dnsProbePlan?.serverNameMapInput) {
    serverNameMap = parseNameMap(prev.dnsProbePlan?.serverNameMapInput ?? "");
  }

  const newDnsProbePlan: DNSProbePlan = {
    ...prev.dnsProbePlan,
    domains: dedup(prev.dnsProbePlan?.domainsInput?.split(",") || [])
      .map((d) => d.trim())
      .filter((d) => d.length > 0),
    resolvers: dedup(prev.dnsProbePlan?.resolversInput?.split(",") || [])
      .map((r) => r.trim())
      .filter((r) => r.length > 0),
  };
  const dnsTgts = expandDNSProbePlan(newDnsProbePlan, serverNameMap).targets;
  return Promise.resolve({
    ...prev,
    dnsProbePlan: newDnsProbePlan,
    dnsProbeTargets: dnsTgts,
  });
}

function expandHTTPProbes(prev: PendingTask): Promise<PendingTask> {
  // Parse headers input into Record<string, string>
  // Only parse headers if the addHeaderSW switch is enabled
  const httpHeaders: Record<string, string> = {};
  if (prev.addHeaderSW && prev.headersInput) {
    prev.headersInput.split("\n").forEach((line) => {
      const colonIndex = line.indexOf(":");
      if (colonIndex > 0) {
        const key = line.substring(0, colonIndex).trim();
        const value = line.substring(colonIndex + 1).trim();
        if (key && value) {
          httpHeaders[key] = value;
        }
      }
    });
  }

  // Parse URLs from targetsInput
  const httpUrls = dedup(prev.targetsInput?.split(",") ?? [])
    .map((u) => u.trim())
    .filter((u) => u.length > 0);

  // Create HTTP targets
  const httpTgts: HTTPTarget[] = httpUrls.map((url) => ({
    url,
    correlationId: url,
    extraHeaders: Object.keys(httpHeaders).length > 0 ? httpHeaders : undefined,
    proto: prev.selectingHttpTransport || defaultHTTPProto,
    inetFamilyPreference: prev.selectingIPPref || defaultIPPref,
    resolver: defaultResolver,
  }));

  return Promise.resolve({
    ...prev,
    httpProbeTargets: httpTgts.length > 0 ? httpTgts : undefined,
  });
}

async function expandTask(prev: PendingTask): Promise<PendingTask> {
  let expandedTask: PendingTask = {
    ...prev,
    targets: dedup(prev.targetsInput?.split(",") ?? [])
      .map((t) => t.trim())
      .filter((t) => t.length > 0),
    taskId: generateRandomTaskId(),
  };

  expandedTask = await expandDNSProbeTask(expandedTask);

  expandedTask = await expandHTTPProbes(expandedTask);

  return Promise.resolve(expandedTask);
}

export function TaskCreatorPanel(props: {
  onNewTaskConfirm: (task: PendingTask) => void;
}) {
  const [pendingTask, setPendingTask] = useState<PendingTask>(() => {
    return {
      sources: [],
      targets: [],
      taskId: "",
      type: "ping",
      dnsProbePlan: {
        transport: "udp",
        type: "a",
        domains: [],
        resolvers: [],
      },
    };
  });
  const [openTaskConfirmDialog, setOpenTaskConfirmDialog] =
    useState<boolean>(false);
  const { onNewTaskConfirm } = props;
  const [isPending, startTransition] = useTransition();

  return (
    <Fragment>
      <Card>
        <CardContent>
          <Box
            sx={{
              display: "flex",
              justifyContent: "space-between",
              flexWrap: "wrap",
              gap: 2,
            }}
          >
            <Box
              sx={{
                display: "flex",
                alignItems: "center",
                gap: 2,
                flexWrap: "wrap",
              }}
            >
              <Typography variant="h6">
                <SiteName />
              </Typography>
            </Box>

            <Button
              variant="contained"
              color="primary"
              loading={isPending}
              onClick={() => {
                startTransition(async function () {
                  await justSleep(1000); // leave some room for improvement ;)
                  const expandedTask = await expandTask(pendingTask);
                  startTransition(() => {
                    setPendingTask(expandedTask);
                  });
                  startTransition(() => {
                    setOpenTaskConfirmDialog(true);
                  });
                });
              }}
            >
              Add Task
            </Button>
          </Box>
          <Box
            sx={{
              marginTop: 1,
              display: "flex",
              justifyContent: "space-between",
              alignItems: "center",
              flexWrap: "wrap",
              gap: 2,
            }}
          >
            <Box
              sx={{
                display: "flex",
                gap: 2,
                flexWrap: "wrap",
                alignItems: "center",
              }}
            >
              <TaskTypeSelector
                pendingTask={pendingTask}
                setPendingTask={setPendingTask}
              />
            </Box>
          </Box>
          {pendingTask.type !== "route" && pendingTask.type !== "ip-query" && (
            <Box sx={{ marginTop: 1 }}>
              {pendingTask.type === "dns" ? (
                <DNSProbeTransportSelect
                  pendingTask={pendingTask}
                  setPendingTask={setPendingTask}
                />
              ) : pendingTask.type === "http" ? (
                <HTTPProbeTransportSelect
                  pendingTask={pendingTask}
                  setPendingTask={setPendingTask}
                />
              ) : (
                <PingTaskDefaultTransportOptionsPanel
                  pendingTask={pendingTask}
                  setPendingTask={setPendingTask}
                />
              )}
            </Box>
          )}
          <Box sx={{ marginTop: 1 }}>
            <PingTaskSourceSelector
              pendingTask={pendingTask}
              setPendingTask={setPendingTask}
            />
          </Box>
          <Box sx={{ marginTop: 1 }}>
            {pendingTask.type === "dns" ? (
              <DNSProbeTaskPanel
                pendingTask={pendingTask}
                setPendingTask={setPendingTask}
              />
            ) : pendingTask.type === "http" ? (
              <HTTPProbeTaskPanel
                pendingTask={pendingTask}
                setPendingTask={setPendingTask}
              />
            ) : pendingTask.type === "route" ? (
              <RouteQueryTaskPanel
                pendingTask={pendingTask}
                setPendingTask={setPendingTask}
              />
            ) : pendingTask.type === "ip-query" ? (
              <IPQueryTaskPanel
                pendingTask={pendingTask}
                setPendingTask={setPendingTask}
              />
            ) : (
              <DefaultTaskTargetInput
                pendingTask={pendingTask}
                setPendingTask={setPendingTask}
              />
            )}
          </Box>
        </CardContent>
      </Card>
      <TaskConfirmDialog
        pendingTask={pendingTask}
        open={openTaskConfirmDialog}
        onCancel={() => {
          setOpenTaskConfirmDialog(false);
        }}
        onConfirm={() => {
          onNewTaskConfirm(pendingTask);
          setOpenTaskConfirmDialog(false);
        }}
      />
    </Fragment>
  );
}
