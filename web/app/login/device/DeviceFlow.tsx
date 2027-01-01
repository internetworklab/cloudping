"use client";

import { useRef, useState } from "react";
import { Button, Stack } from "@mui/material";
import {
  cliClientLabel,
  describeCLIAuthError,
  deviceReturnTo,
  formatUserCode,
  normalizeUserCode,
  useDeviceDecision,
  useDeviceStatus,
  USER_CODE_MAX_LENGTH,
  USER_CODE_MIN_LENGTH,
  type CLIAuthDecision,
  type CLIAuthRequest,
} from "@/apis/cli-auth";
import { ApprovalPanel } from "@/components/auth/ApprovalPanel";
import { AuthCard, AuthError, AuthLoading, AuthNotice } from "@/components/auth/AuthCard";
import { DeviceCodeForm } from "@/components/auth/DeviceCodeForm";
import { ProviderOptions } from "@/components/auth/ProviderOptions";
import { useSubmitGuard } from "@/components/auth/useSubmitGuard";
import { siteName } from "@/lib/site";

// The same term as the field label and the approval summary: this is the RFC 8628 user_code,
// never the device_code the CLI polls with.
const TITLE = "Enter the code from terminal";
const INVALID_CODE = `Enter the code from terminal: ${USER_CODE_MIN_LENGTH}–${USER_CODE_MAX_LENGTH} letters or digits, hyphens allowed.`;

export interface DeviceFlowProps {
  /** Raw `user_code` query value, or null when the URL has none. */
  initialUserCode: string | null;
}

export interface DeviceViewInput {
  data?: CLIAuthRequest;
  isError: boolean;
  error: unknown;
}

interface DeviceOutcome {
  code: string;
  operation: number;
  decision: CLIAuthDecision;
}

/** What the page shows for one submitted code and one status query. */
export type DeviceView =
  | { kind: "entry" }
  | { kind: "loading"; code: string }
  | { kind: "error"; code: string; message: string }
  | { kind: "request"; code: string; request: CLIAuthRequest };

export function deviceView(code: string | null, query: DeviceViewInput): DeviceView {
  if (code === null) return { kind: "entry" };
  // A state already loaded stays on screen, including while a background refresh fails.
  if (query.data !== undefined) return { kind: "request", code, request: query.data };
  if (query.isError) return { kind: "error", code, message: describeCLIAuthError(query.error, "device") };
  return { kind: "loading", code };
}

/** Device Authorization Grant: enter the code from the terminal, sign in, approve or deny. */
export function DeviceFlow({ initialUserCode }: DeviceFlowProps) {
  const [input, setInput] = useState(() => formatUserCode(initialUserCode ?? ""));
  const [codeError, setCodeError] = useState<string | null>(() =>
    initialUserCode !== null && normalizeUserCode(initialUserCode) === null ? INVALID_CODE : null,
  );
  const [code, setCode] = useState<string | null>(() => normalizeUserCode(initialUserCode));
  const [editing, setEditing] = useState(false);
  const [outcome, setOutcome] = useState<DeviceOutcome | null>(null);
  const [failure, setFailure] = useState<unknown>(null);
  const status = useDeviceStatus(code);
  const decision = useDeviceDecision();
  const codeGuard = useSubmitGuard();
  const decisionGuard = useSubmitGuard();
  const operation = useRef(0);
  const runningDecision = useRef<DeviceOutcome | null>(null);
  const isDecisionPending = () => runningDecision.current !== null || decision.isPending;
  const decisionPending = isDecisionPending();

  const changeCode = (value: string) => {
    if (isDecisionPending()) return;
    setInput(formatUserCode(value));
    if (codeError !== null) setCodeError(null);
  };

  const submitCode = () => {
    if (isDecisionPending()) return;
    const next = normalizeUserCode(input);
    if (next === null) {
      setCodeError(INVALID_CODE);
      return;
    }
    const again = next === code;
    if (again && !codeGuard.begin()) return;
    setCodeError(null);
    setEditing(false);
    setOutcome(null);
    setFailure(null);
    decision.reset();
    if (again) {
      // The form is replaced by the result as soon as a code is accepted, so a repeated submit
      // can only be a second click on a code that was already looked up: ask once, not twice.
      void Promise.resolve(status.refetch()).finally(codeGuard.end);
      return;
    }
    operation.current += 1;
    setCode(next);
    // Keep the address bar on the submitted code, so a reload lands on the same grant.
    window.history.replaceState(null, "", deviceReturnTo(next));
  };

  const editCode = () => {
    if (isDecisionPending()) return;
    operation.current += 1;
    setFailure(null);
    setOutcome(null);
    setEditing(true);
  };

  const recheck = () => {
    if (isDecisionPending()) return;
    operation.current += 1;
    setFailure(null);
    decision.reset();
    void status.refetch();
  };

  const decide = async (choice: CLIAuthDecision) => {
    if (code === null || runningDecision.current !== null || !decisionGuard.begin()) return;
    const current = { code, operation: ++operation.current, decision: choice };
    runningDecision.current = current;
    const isCurrent = () => operation.current === current.operation && runningDecision.current === current;
    setFailure(null);
    try {
      await decision.mutateAsync({ userCode: current.code, decision: choice });
      if (isCurrent()) setOutcome(current);
    } catch (error) {
      if (isCurrent()) setFailure(error);
    } finally {
      // A stale completion must never unlock a newer operation's submission guard.
      if (runningDecision.current === current) {
        runningDecision.current = null;
        decisionGuard.end();
      }
    }
  };

  const view = editing ? { kind: "entry" as const } : deviceView(code, status);
  if (view.kind === "entry") {
    return (
      <AuthCard
        title={TITLE}
        description={`The ${siteName} CLI printed a code in your terminal. Enter it here to sign in on this device.`}
      >
        <DeviceCodeForm
          autoFocus
          disabled={decisionPending}
          value={input}
          error={codeError}
          onChange={changeCode}
          onSubmit={submitCode}
        />
      </AuthCard>
    );
  }
  if (view.kind === "loading") {
    return (
      <AuthCard title={TITLE}>
        <AuthLoading label="Checking the code…" />
      </AuthCard>
    );
  }
  if (view.kind === "error") {
    return (
      <AuthCard title={TITLE}>
        <Stack spacing={1.5} alignItems="center">
          <AuthError message={view.message} retrying={status.isFetching} onRetry={() => void status.refetch()} />
          <Button variant="text" disabled={decisionPending} onClick={editCode}>
            Use a different code
          </Button>
        </Stack>
      </AuthCard>
    );
  }

  const { request } = view;
  const currentOutcome =
    outcome !== null && outcome.code === view.code && outcome.operation === operation.current ? outcome.decision : null;
  const state = currentOutcome === "approve" ? "completed" : currentOutcome === "deny" ? "denied" : request.status;
  switch (state) {
    case "login_required":
      return (
        <AuthCard title={`Sign in to ${siteName}`} description={`Sign in to continue with the code ${view.code}.`}>
          <Stack spacing={1.5}>
            <ProviderOptions returnTo={deviceReturnTo(view.code)} />
            <Button variant="text" disabled={decisionPending} onClick={editCode}>
              Use a different code
            </Button>
          </Stack>
        </AuthCard>
      );
    case "approval_required":
      return (
        <AuthCard title={`Authorize ${cliClientLabel(request.client_id, siteName)}`}>
          <Stack spacing={1.5}>
            <ApprovalPanel
              flow="device"
              request={request}
              code={view.code}
              pending={
                runningDecision.current?.code === view.code
                  ? runningDecision.current.decision
                  : decision.isPending && decision.variables
                    ? decision.variables.decision
                    : null
              }
              failure={failure ?? undefined}
              onDecide={decide}
              onRecheck={recheck}
            />
            <Button variant="text" disabled={decisionPending} onClick={editCode}>
              Use a different code
            </Button>
          </Stack>
        </AuthCard>
      );
    case "completed":
      return (
        <AuthCard title="You are signed in">
          <AuthNotice severity="success" title="The CLI is authorized">
            Return to your terminal; it has what it needs. You can close this page.
          </AuthNotice>
        </AuthCard>
      );
    case "denied":
      return (
        <AuthCard title="Request denied">
          <AuthNotice severity="info" title="The CLI did not receive access">
            You can close this page and return to your terminal.
          </AuthNotice>
        </AuthCard>
      );
    case "expired":
      return (
        <AuthCard title="This code has expired">
          <Stack spacing={1.5}>
            <AuthNotice severity="warning" title="The CLI is no longer waiting for this code">
              Start the sign-in again from your terminal to get a new code.
            </AuthNotice>
            <Button variant="text" disabled={decisionPending} onClick={editCode}>
              Use a different code
            </Button>
          </Stack>
        </AuthCard>
      );
  }
}
