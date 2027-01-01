"use client";

import {
  Box,
  Button,
  FormControlLabel,
  Stack,
  Switch,
  TextField,
  Typography,
} from "@mui/material";
import ExpandLessRounded from "@mui/icons-material/ExpandLessRounded";
import ExpandMoreRounded from "@mui/icons-material/ExpandMoreRounded";
import TuneRounded from "@mui/icons-material/TuneRounded";
import { Segmented } from "@/components/Segmented";
import { defaultProbeOptions, type ProbeOptions } from "@/lib/draft";
import { countLabel, formatDuration } from "@/lib/format";

// Advanced probe parameters. Hidden by default; the trigger states the values
// in effect so nobody has to open it to know what will run.

export function optionsSummary(options: ProbeOptions, traceroute: boolean): string {
  const parts = [
    options.continuous ? "Continuous" : countLabel(Number(options.count) || 0, "probe"),
    formatDuration(Number(options.intervalMS)),
    options.protocol.toUpperCase(),
    options.ipVersion === "any" ? "any IP" : options.ipVersion === "v4" ? "IPv4" : "IPv6",
  ];
  if (traceroute) parts.push(`max ${options.maxHops} hops`);
  return parts.join(" · ");
}

export function OptionsTrigger(props: { summary: string; open: boolean; onToggle: () => void }) {
  return (
    <Button
      variant="text"
      onClick={props.onToggle}
      aria-expanded={props.open}
      startIcon={<TuneRounded fontSize="small" />}
      endIcon={props.open ? <ExpandLessRounded /> : <ExpandMoreRounded />}
      sx={{ color: "var(--cp-text-2)" }}
    >
      Options
      <Box
        component="span"
        className="cp-tabular"
        sx={{ display: { xs: "none", lg: "inline" }, color: "var(--cp-text-3)", fontWeight: 500 }}
      >
        {props.summary}
      </Box>
    </Button>
  );
}

export function Field(props: { label: string; children: React.ReactNode }) {
  return (
    <Box>
      <Typography
        variant="caption"
        sx={{ display: "block", mb: 0.75, color: "var(--cp-text-2)", fontWeight: 600 }}
      >
        {props.label}
      </Typography>
      {props.children}
    </Box>
  );
}

export function NumberField(props: {
  value: string;
  onChange: (value: string) => void;
  min: number;
  max: number;
  disabled?: boolean;
}) {
  return (
    <TextField
      type="number"
      value={props.value}
      disabled={props.disabled}
      onChange={(event) => props.onChange(event.target.value)}
      slotProps={{ htmlInput: { min: props.min, max: props.max, inputMode: "numeric" } }}
      sx={{ width: 112 }}
    />
  );
}

export function OptionsPanel(props: {
  options: ProbeOptions;
  traceroute: boolean;
  onChange: (options: ProbeOptions) => void;
}) {
  const { options, traceroute, onChange } = props;
  const set = (patch: Partial<ProbeOptions>) => onChange({ ...options, ...patch });
  const isDefault = JSON.stringify(options) === JSON.stringify(defaultProbeOptions);
  return (
    <Box
      sx={{
        display: "grid",
        gap: 2,
        gridTemplateColumns: { xs: "1fr", sm: "repeat(2, minmax(0, 1fr))", md: "repeat(4, minmax(0, 1fr))" },
        alignItems: "end",
      }}
    >
      <Field label="Protocol">
        <Segmented
          ariaLabel="Protocol"
          size="sm"
          fullWidth
          value={options.protocol}
          onChange={(protocol) => set({ protocol })}
          options={[
            { value: "icmp", label: "ICMP" },
            { value: "udp", label: "UDP" },
            ...(!traceroute ? [{ value: "tcp" as const, label: "TCP" }] : []),
          ]}
        />
      </Field>
      <Field label="IP version">
        <Segmented
          ariaLabel="IP version"
          size="sm"
          fullWidth
          value={options.ipVersion}
          onChange={(ipVersion) => set({ ipVersion })}
          options={[
            { value: "any", label: "Any" },
            { value: "v4", label: "IPv4" },
            { value: "v6", label: "IPv6" },
          ]}
        />
      </Field>
      <Field label="Probes">
        <Stack direction="row" spacing={1} alignItems="center">
          <NumberField
            value={options.count}
            onChange={(count) => set({ count })}
            min={1}
            max={1000}
            disabled={options.continuous}
          />
          <FormControlLabel
            sx={{ m: 0, gap: 0.5 }}
            control={
              <Switch
                checked={options.continuous}
                onChange={(event) => set({ continuous: event.target.checked })}
              />
            }
            label={<Typography variant="caption">Continuous</Typography>}
          />
        </Stack>
      </Field>
      <Field label="Interval (ms)">
        <NumberField value={options.intervalMS} onChange={(intervalMS) => set({ intervalMS })} min={1} max={3_600_000} />
      </Field>
      <Field label="Timeout (ms)">
        <NumberField value={options.timeoutMS} onChange={(timeoutMS) => set({ timeoutMS })} min={1} max={600_000} />
      </Field>
      {traceroute && (
        <Field label="First TTL">
          <NumberField value={options.firstTTL} onChange={(firstTTL) => set({ firstTTL })} min={1} max={255} />
        </Field>
      )}
      {traceroute && (
        <Field label="Max hops">
          <NumberField value={options.maxHops} onChange={(maxHops) => set({ maxHops })} min={1} max={255} />
        </Field>
      )}
      <Box sx={{ gridColumn: "1 / -1", display: "flex", justifyContent: "flex-end" }}>
        <Button size="small" onClick={() => onChange(defaultProbeOptions)} disabled={isDefault}>
          Reset to defaults
        </Button>
      </Box>
    </Box>
  );
}
