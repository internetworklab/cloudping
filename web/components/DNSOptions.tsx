"use client";

import { Box, Button, Stack, Typography } from "@mui/material";
import { DNS_QUERY_TYPES, DNS_TRANSPORTS } from "@/apis/task-request";
import { Field, NumberField } from "@/components/AdvancedOptions";
import { Segmented } from "@/components/Segmented";
import { defaultDNSOptions, defaultProbeOptions, type DNSOptions, type ProbeOptions } from "@/lib/draft";
import { dnsTransportLabel } from "@/lib/dns";
import { countLabel, formatDuration } from "@/lib/format";

// DNS parameters. Plain UDP and A records are the defaults; DoT and DoH are
// only ever selected here, never inferred from anything else in the draft.

export function dnsOptionsSummary(options: ProbeOptions, dns: DNSOptions): string {
  return [
    dns.queryType.toUpperCase(),
    dnsTransportLabel(dns.transport),
    countLabel(Number(options.count) || 0, "query", "queries"),
    formatDuration(Number(options.intervalMS)),
    formatDuration(Number(options.timeoutMS)),
  ].join(" · ");
}

export function DNSOptionsPanel(props: {
  options: ProbeOptions;
  dns: DNSOptions;
  onChangeOptions: (options: ProbeOptions) => void;
  onChangeDNS: (dns: DNSOptions) => void;
}) {
  const { options, dns, onChangeOptions, onChangeDNS } = props;
  const set = (patch: Partial<ProbeOptions>) => onChangeOptions({ ...options, ...patch });
  const isDefault = dns.queryType === defaultDNSOptions.queryType
    && dns.transport === defaultDNSOptions.transport
    && options.count === defaultProbeOptions.count
    && options.intervalMS === defaultProbeOptions.intervalMS
    && options.timeoutMS === defaultProbeOptions.timeoutMS;
  const secure = dns.transport === "tls" || dns.transport === "http/2" || dns.transport === "http/3";
  return (
    <Box
      sx={{
        display: "grid",
        gap: 2,
        gridTemplateColumns: { xs: "1fr", sm: "repeat(2, minmax(0, 1fr))", md: "repeat(4, minmax(0, 1fr))" },
        alignItems: "end",
      }}
    >
      <Field label="Query type">
        <Segmented
          ariaLabel="Query type"
          size="sm"
          fullWidth
          value={dns.queryType}
          onChange={(queryType) => onChangeDNS({ ...dns, queryType })}
          options={DNS_QUERY_TYPES.map((value) => ({ value, label: value.toUpperCase() }))}
        />
      </Field>
      <Field label="Transport">
        <Segmented
          ariaLabel="Transport"
          size="sm"
          fullWidth
          value={dns.transport}
          onChange={(transport) => onChangeDNS({ ...dns, transport })}
          options={DNS_TRANSPORTS.map((value) => ({ value, label: dnsTransportLabel(value) }))}
        />
      </Field>
      <Field label="Queries">
        <NumberField value={options.count} onChange={(count) => set({ count })} min={1} max={1000} />
      </Field>
      <Field label="Interval (ms)">
        <NumberField value={options.intervalMS} onChange={(intervalMS) => set({ intervalMS })} min={1} max={3_600_000} />
      </Field>
      <Field label="Timeout (ms)">
        <NumberField value={options.timeoutMS} onChange={(timeoutMS) => set({ timeoutMS })} min={10} max={10_000} />
      </Field>
      <Box sx={{ gridColumn: "1 / -1" }}>
        <Typography variant="caption" color="text.secondary">
          {secure
            ? "Add a server name after a resolver address to authenticate it, for example “1.1.1.1 dns.google”. DoH resolvers must be HTTPS URLs with an IP-literal host."
            : "Plain UDP and TCP queries are sent to port 53 unless the resolver address names a port."}
        </Typography>
      </Box>
      <Stack direction="row" justifyContent="flex-end" sx={{ gridColumn: "1 / -1" }}>
        <Button
          size="small"
          disabled={isDefault}
          onClick={() => {
            onChangeDNS({ ...dns, queryType: defaultDNSOptions.queryType, transport: defaultDNSOptions.transport });
            onChangeOptions({
              ...options,
              count: defaultProbeOptions.count,
              intervalMS: defaultProbeOptions.intervalMS,
              timeoutMS: defaultProbeOptions.timeoutMS,
            });
          }}
        >
          Reset to defaults
        </Button>
      </Stack>
    </Box>
  );
}
