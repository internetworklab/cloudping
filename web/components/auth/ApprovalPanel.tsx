"use client";

import { Fragment } from "react";
import { Alert, Box, Button, CircularProgress, Stack, Typography } from "@mui/material";
import {
  cliClientLabel,
  describeCLIAuthError,
  type CLIAuthDecision,
  type CLIAuthFlow,
  type CLIAuthRequest,
} from "@/apis/cli-auth";
import { siteName } from "@/lib/site";

// The buttons stay focusable while a decision is in flight (aria-disabled, not disabled), so
// keyboard focus is not dropped to the document when the user activates one.
const BUSY_SX = { "&[aria-disabled='true']": { opacity: 0.6, cursor: "default" } };

export interface GrantSummaryProps {
  clientId: string;
  scope: string;
  /**
   * RFC 8628 user_code being approved, shown so the user can compare it with the terminal. It is
   * not the device_code: that is the CLI's polling secret and never reaches the browser.
   */
  code?: string;
}

/** What the CLI is asking for, as the Hub reported it. */
export function GrantSummary({ clientId, scope, code }: GrantSummaryProps) {
  const rows: [string, string][] = [
    ...(code ? ([["Code from terminal", code]] as [string, string][]) : []),
    ["Client ID", clientId || "not specified"],
    ["Scope", scope || "not specified"],
  ];
  return (
    <Box
      component="dl"
      sx={{
        m: 0,
        p: 1.5,
        display: "grid",
        gridTemplateColumns: "auto minmax(0, 1fr)",
        columnGap: 2,
        rowGap: 0.75,
        borderRadius: 2,
        border: "1px solid var(--cp-border)",
        backgroundColor: "var(--cp-surface-2)",
      }}
    >
      {rows.map(([label, value]) => (
        <Fragment key={label}>
          <Box component="dt" sx={{ color: "var(--cp-text-2)", fontSize: 13 }}>
            {label}
          </Box>
          <Box component="dd" className="cp-mono" sx={{ m: 0, fontSize: 13, overflowWrap: "anywhere" }}>
            {value}
          </Box>
        </Fragment>
      ))}
    </Box>
  );
}

export interface DecisionButtonsProps {
  /** The decision being submitted, or null when the buttons are idle. */
  pending: CLIAuthDecision | null;
  onDecide: (decision: CLIAuthDecision) => void;
}

export function DecisionButtons({ pending, onDecide }: DecisionButtonsProps) {
  const busy = pending !== null;
  const spinner = <CircularProgress size={16} color="inherit" />;
  return (
    <Stack direction={{ xs: "column", sm: "row" }} spacing={1.25}>
      <Button
        variant="contained"
        size="large"
        fullWidth
        aria-disabled={busy}
        startIcon={pending === "approve" ? spinner : undefined}
        onClick={() => onDecide("approve")}
        sx={BUSY_SX}
      >
        Allow
      </Button>
      <Button
        variant="outlined"
        size="large"
        fullWidth
        aria-disabled={busy}
        startIcon={pending === "deny" ? spinner : undefined}
        onClick={() => onDecide("deny")}
        sx={BUSY_SX}
      >
        Deny
      </Button>
    </Stack>
  );
}

export interface ApprovalPanelProps {
  flow: CLIAuthFlow;
  request: CLIAuthRequest;
  pending: CLIAuthDecision | null;
  /** A failed decision, shown above the buttons. */
  failure?: unknown;
  onDecide: (decision: CLIAuthDecision) => void;
  /** Re-reads the request after a failed decision. */
  onRecheck?: () => void;
  /** RFC 8628 user_code being approved; see GrantSummaryProps.code. */
  code?: string;
}

/** The approval step: who asks for what, a failed attempt, and Allow / Deny. */
export function ApprovalPanel({ flow, request, pending, failure, onDecide, onRecheck, code }: ApprovalPanelProps) {
  const client = cliClientLabel(request.client_id, siteName);
  return (
    <Stack spacing={2.5}>
      <Typography variant="body2" color="text.secondary">
        {client} is asking to access your {siteName} account. Allow it only if you started this sign-in from your terminal.
      </Typography>
      <GrantSummary clientId={request.client_id} scope={request.scope} code={code} />
      {failure ? (
        <Stack spacing={1.5} alignItems="center">
          <Alert severity="error">{describeCLIAuthError(failure, flow)}</Alert>
          {onRecheck ? (
            <Button variant="outlined" onClick={onRecheck}>
              Check again
            </Button>
          ) : null}
        </Stack>
      ) : null}
      <DecisionButtons pending={pending} onDecide={onDecide} />
    </Stack>
  );
}
