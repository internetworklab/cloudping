"use client";

import { useState } from "react";
import {
  authorizeReturnTo,
  cliClientLabel,
  describeCLIAuthError,
  normalizeRequestId,
  useAuthorizeDecision,
  useAuthorizeStatus,
  validateLoopbackRedirectURI,
  type CLIAuthDecision,
  type CLIAuthRequest,
} from "@/apis/cli-auth";
import { ApprovalPanel } from "@/components/auth/ApprovalPanel";
import { AuthCard, AuthError, AuthLoading, AuthNotice } from "@/components/auth/AuthCard";
import { ProviderOptions } from "@/components/auth/ProviderOptions";
import { useSubmitGuard } from "@/components/auth/useSubmitGuard";
import { siteName } from "@/lib/site";

export interface AuthorizeFlowProps {
  /** Raw `request_id` query value, or null when the URL has none. */
  requestId: string | null;
}

export interface AuthorizeViewInput {
  data?: CLIAuthRequest;
  isError: boolean;
  error: unknown;
}

/** What the page shows for one request id and one status query. */
export type AuthorizeView =
  | { kind: "invalid" }
  | { kind: "loading" }
  | { kind: "error"; message: string }
  | { kind: "request"; request: CLIAuthRequest };

export function authorizeView(requestId: string | null, query: AuthorizeViewInput): AuthorizeView {
  if (normalizeRequestId(requestId) === null) return { kind: "invalid" };
  // A state already loaded stays on screen, including while a background refresh fails.
  if (query.data !== undefined) return { kind: "request", request: query.data };
  if (query.isError) return { kind: "error", message: describeCLIAuthError(query.error, "authorize") };
  return { kind: "loading" };
}

/** Authorization Code Flow with PKCE: sign in, approve or deny, then hand the result to the CLI. */
export function AuthorizeFlow({ requestId }: AuthorizeFlowProps) {
  const id = normalizeRequestId(requestId);
  const status = useAuthorizeStatus(id);
  const decision = useAuthorizeDecision();
  const { begin, end } = useSubmitGuard();
  const [phase, setPhase] = useState<"idle" | "redirecting" | "blocked">("idle");
  const [failure, setFailure] = useState<unknown>(null);

  const recheck = () => {
    end();
    setFailure(null);
    setPhase("idle");
    decision.reset();
    void status.refetch();
  };

  const decide = async (choice: CLIAuthDecision) => {
    if (id === null || !begin()) return;
    setFailure(null);
    try {
      const result = await decision.mutateAsync({ requestId: id, decision: choice });
      const target = validateLoopbackRedirectURI(result.redirect_uri);
      if (target === null) {
        end();
        setPhase("blocked");
        return;
      }
      // The guard stays closed: this page is leaving for the CLI callback and must not decide twice.
      setPhase("redirecting");
      window.location.assign(target);
    } catch (error) {
      end();
      setFailure(error);
    }
  };

  if (phase === "redirecting") {
    return (
      <AuthCard title="Returning to your terminal">
        <AuthLoading label="Handing the result to the CLI…" />
      </AuthCard>
    );
  }
  if (phase === "blocked") {
    return (
      <AuthCard title="Could not reach the CLI">
        <AuthError
          message="The server returned a callback address that is not a local CLI listener, so nothing was opened."
          onRetry={recheck}
          retryLabel="Check again"
        />
      </AuthCard>
    );
  }

  const view = authorizeView(id, status);
  switch (view.kind) {
    case "invalid":
      return (
        <AuthCard title="Authorization request not found">
          <AuthNotice severity="warning" title="This link is not a CLI sign-in request">
            Start the sign-in again from your terminal and open the link it prints.
          </AuthNotice>
        </AuthCard>
      );
    case "loading":
      return (
        <AuthCard title={`Sign in to ${siteName}`}>
          <AuthLoading label="Checking the authorization request…" />
        </AuthCard>
      );
    case "error":
      return (
        <AuthCard title={`Sign in to ${siteName}`}>
          <AuthError message={view.message} retrying={status.isFetching} onRetry={() => void status.refetch()} />
        </AuthCard>
      );
    case "request":
      switch (view.request.status) {
        case "login_required":
          return (
            <AuthCard
              title={`Sign in to ${siteName}`}
              description={`The ${siteName} CLI is waiting for you to sign in. Choose how you would like to continue.`}
            >
              <ProviderOptions returnTo={authorizeReturnTo(id ?? "")} />
            </AuthCard>
          );
        case "approval_required":
          return (
            <AuthCard title={`Authorize ${cliClientLabel(view.request.client_id, siteName)}`}>
              <ApprovalPanel
                flow="authorize"
                request={view.request}
                pending={decision.isPending && decision.variables ? decision.variables.decision : null}
                failure={failure ?? undefined}
                onDecide={decide}
                onRecheck={recheck}
              />
            </AuthCard>
          );
        case "completed":
          return (
            <AuthCard title="You are signed in">
              <AuthNotice severity="success" title="This sign-in request is already complete">
                You can close this page and return to your terminal.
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
            <AuthCard title="This request has expired">
              <AuthNotice severity="warning" title="The CLI is no longer waiting for this request">
                Start the sign-in again from your terminal to get a new link.
              </AuthNotice>
            </AuthCard>
          );
      }
  }
}
