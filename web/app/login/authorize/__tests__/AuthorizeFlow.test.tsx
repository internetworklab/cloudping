import { isValidElement, type ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from "vitest";
import {
  CLIAuthError,
  useAuthorizeDecision,
  useAuthorizeStatus,
  type AuthorizeDecisionResult,
  type CLIAuthDecision,
  type CLIAuthRequest,
} from "@/apis/cli-auth";
import { ApprovalPanel, type ApprovalPanelProps } from "@/components/auth/ApprovalPanel";
import {
  AuthCard,
  AuthError,
  AuthLoading,
  AuthNotice,
  type AuthCardProps,
  type AuthErrorProps,
  type AuthNoticeProps,
} from "@/components/auth/AuthCard";
import { ProviderOptions, type ProviderOptionsProps } from "@/components/auth/ProviderOptions";
import type { HookRuntime } from "../../__tests__/hook-runtime";
import { AuthorizeFlow, authorizeView, type AuthorizeFlowProps } from "../AuthorizeFlow";

// The flow is rendered without a DOM: React runs on the small hooks runtime of
// ../__tests__/hook-runtime, and the presentational children record the props they receive.
const mocks = vi.hoisted(() => ({
  captured: {
    card: null as AuthCardProps | null,
    loading: null as { label: string } | null,
    error: null as AuthErrorProps | null,
    notice: null as AuthNoticeProps | null,
    approval: null as ApprovalPanelProps | null,
    providers: null as ProviderOptionsProps | null,
  },
  runtime: null as HookRuntime | null,
}));

vi.mock("react", async (importOriginal) => {
  const actual = await importOriginal<typeof import("react")>();
  const { createHookRuntime } = await import("../../__tests__/hook-runtime");
  mocks.runtime = createHookRuntime();
  return { ...actual, ...mocks.runtime.hooks };
});

vi.mock("@/apis/cli-auth", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/apis/cli-auth")>();
  return { ...actual, useAuthorizeStatus: vi.fn(), useAuthorizeDecision: vi.fn() };
});

vi.mock("@/components/auth/AuthCard", () => ({
  AuthCard: (props: AuthCardProps) => {
    mocks.captured.card = props;
    return null;
  },
  AuthLoading: (props: { label: string }) => {
    mocks.captured.loading = props;
    return null;
  },
  AuthError: (props: AuthErrorProps) => {
    mocks.captured.error = props;
    return null;
  },
  AuthNotice: (props: AuthNoticeProps) => {
    mocks.captured.notice = props;
    return null;
  },
}));

vi.mock("@/components/auth/ApprovalPanel", () => ({
  ApprovalPanel: (props: ApprovalPanelProps) => {
    mocks.captured.approval = props;
    return null;
  },
}));

vi.mock("@/components/auth/ProviderOptions", () => ({
  ProviderOptions: (props: ProviderOptionsProps) => {
    mocks.captured.providers = props;
    return null;
  },
}));

const recorders = new Set<unknown>([AuthCard, AuthLoading, AuthError, AuthNotice, ApprovalPanel, ProviderOptions]);

// Hands the element tree to the recording children; nothing else is rendered.
function expand(node: ReactNode): void {
  if (Array.isArray(node)) {
    node.forEach(expand);
    return;
  }
  if (!isValidElement(node)) return;
  const { type, props } = node;
  const children = (props as { children?: ReactNode }).children;
  if (typeof type === "function" && recorders.has(type)) (type as (props: unknown) => null)(props);
  expand(children);
}

function runtime(): HookRuntime {
  if (mocks.runtime === null) throw new Error("The React mock is not installed");
  return mocks.runtime;
}

/** Runs the flow with the state it has so far and returns what the children received. */
function render(props: AuthorizeFlowProps): typeof mocks.captured {
  for (const key of Object.keys(mocks.captured) as (keyof typeof mocks.captured)[]) mocks.captured[key] = null;
  expand(runtime().render(AuthorizeFlow, props));
  return mocks.captured;
}

type StatusQuery = ReturnType<typeof useAuthorizeStatus>;
type DecisionMutation = ReturnType<typeof useAuthorizeDecision>;

function mockStatus(overrides: Partial<StatusQuery> = {}): Mock {
  const refetch = vi.fn().mockResolvedValue(undefined);
  vi.mocked(useAuthorizeStatus).mockReturnValue({
    data: undefined,
    error: null,
    isError: false,
    isFetching: false,
    refetch,
    ...overrides,
  } as unknown as StatusQuery);
  return refetch;
}

function mockDecision(mutateAsync: Mock): Mock {
  const reset = vi.fn();
  vi.mocked(useAuthorizeDecision).mockReturnValue({
    mutateAsync,
    reset,
    isPending: false,
    variables: undefined,
  } as unknown as DecisionMutation);
  return reset;
}

function deferred<T>(): { promise: Promise<T>; resolve: (value: T) => void } {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((resolvePromise) => {
    resolve = resolvePromise;
  });
  return { promise, resolve };
}

const approval: CLIAuthRequest = { status: "approval_required", client_id: "cloudping-cli", scope: "cloudping" };
const callback = "http://127.0.0.1:48123/callback?code=abc&state=xyz";

let assign: Mock;

beforeEach(() => {
  runtime().reset();
  assign = vi.fn();
  vi.stubGlobal("window", { location: { assign } });
  // Every render needs a decision mutation; the decision tests replace this one.
  mockDecision(vi.fn().mockResolvedValue({ redirect_uri: callback }));
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.mocked(useAuthorizeStatus).mockReset();
  vi.mocked(useAuthorizeDecision).mockReset();
});

describe("authorizeView", () => {
  it("rejects an unusable request id whatever the query holds", () => {
    for (const requestId of [null, "", "   ", "bad id", "a".repeat(300)]) {
      expect(authorizeView(requestId, { data: approval, isError: false, error: null })).toEqual({ kind: "invalid" });
    }
  });

  it("loads until the query has an answer or a failure", () => {
    expect(authorizeView("req-1", { isError: false, error: null })).toEqual({ kind: "loading" });
  });

  it("explains a failed load", () => {
    expect(authorizeView("req-1", { isError: true, error: new CLIAuthError("invalid", "detail") })).toEqual({
      kind: "error",
      message: "This authorization request was not found. Start the sign-in again from your terminal.",
    });
  });

  it("keeps a loaded state while a background refresh fails", () => {
    expect(authorizeView("req-1", { data: approval, isError: true, error: new CLIAuthError("server", "detail") })).toEqual({
      kind: "request",
      request: approval,
    });
  });
});

describe("AuthorizeFlow states", () => {
  it.each([null, "", "bad id"])("shows the invalid-request page for %j without asking the Hub", (requestId) => {
    mockStatus();
    const view = render({ requestId });
    expect(view.card?.title).toBe("Authorization request not found");
    expect(view.notice?.severity).toBe("warning");
    expect(view.approval).toBeNull();
    expect(view.providers).toBeNull();
    expect(useAuthorizeStatus).toHaveBeenLastCalledWith(null);
  });

  it("shows progress while the request is loading", () => {
    mockStatus({ isFetching: true });
    const view = render({ requestId: "req-1" });
    expect(view.card?.title).toBe("Sign in to CloudPing");
    expect(view.loading?.label).toBe("Checking the authorization request…");
  });

  it("shows a failed load with Retry", () => {
    const refetch = mockStatus({ isError: true, error: new CLIAuthError("server", "detail"), isFetching: true });
    const view = render({ requestId: "req-1" });
    expect(view.error?.message).toBe("The server could not complete the request. Try again in a moment.");
    expect(view.error?.retrying).toBe(true);
    view.error?.onRetry?.();
    expect(refetch).toHaveBeenCalledTimes(1);
  });

  it("keeps a loaded state while a background refresh fails", () => {
    mockStatus({ data: approval, isError: true, error: new CLIAuthError("server", "detail"), isFetching: true });
    const view = render({ requestId: "req-1" });
    expect(view.approval?.request).toEqual(approval);
    expect(view.error).toBeNull();
  });

  it("lists the providers with a return target on this request", () => {
    mockStatus({ data: { status: "login_required", client_id: "cloudping-cli", scope: "cloudping" } });
    const view = render({ requestId: "req-1" });
    expect(view.card?.title).toBe("Sign in to CloudPing");
    expect(view.providers?.returnTo).toBe("/login/authorize?request_id=req-1");
    expect(view.approval).toBeNull();
  });

  it("names the client and shows what it asks for on the approval page", () => {
    mockStatus({ data: approval });
    const view = render({ requestId: "req-1" });
    expect(view.card?.title).toBe("Authorize CloudPing CLI");
    expect(view.approval?.flow).toBe("authorize");
    expect(view.approval?.request).toEqual(approval);
    expect(view.approval?.pending).toBeNull();
    expect(view.approval?.failure).toBeUndefined();
    expect(view.approval?.code).toBeUndefined();
  });

  it("names an unknown client id as it is", () => {
    mockStatus({ data: { ...approval, client_id: "other-cli" } });
    expect(render({ requestId: "req-1" }).card?.title).toBe("Authorize other-cli");
  });

  it.each([
    ["completed", "You are signed in", "success"],
    ["denied", "Request denied", "info"],
    ["expired", "This request has expired", "warning"],
  ] as const)("shows the %s state without any action", (status, title, severity) => {
    mockStatus({ data: { status, client_id: "cloudping-cli", scope: "cloudping" } });
    const view = render({ requestId: "req-1" });
    expect(view.card?.title).toBe(title);
    expect(view.notice?.severity).toBe(severity);
    expect(view.approval).toBeNull();
    expect(view.providers).toBeNull();
  });
});

describe("AuthorizeFlow decision", () => {
  const decide = (view: typeof mocks.captured, choice: CLIAuthDecision) => Promise.resolve(view.approval?.onDecide(choice));

  it("submits approve once and opens the validated loopback callback", async () => {
    mockStatus({ data: approval });
    const mutateAsync = vi.fn().mockResolvedValue({ redirect_uri: callback } satisfies AuthorizeDecisionResult);
    mockDecision(mutateAsync);
    const view = render({ requestId: "req-1" });
    await decide(view, "approve");
    expect(mutateAsync).toHaveBeenCalledTimes(1);
    expect(mutateAsync).toHaveBeenCalledWith({ requestId: "req-1", decision: "approve" });
    expect(assign).toHaveBeenCalledTimes(1);
    expect(assign).toHaveBeenCalledWith(callback);
    expect(render({ requestId: "req-1" }).loading?.label).toBe("Handing the result to the CLI…");
  });

  it("opens the callback of a deny as well", async () => {
    mockStatus({ data: approval });
    const mutateAsync = vi.fn().mockResolvedValue({ redirect_uri: "http://[::1]:48123/callback?error=access_denied&state=xyz" });
    mockDecision(mutateAsync);
    const view = render({ requestId: "req-1" });
    await decide(view, "deny");
    expect(mutateAsync).toHaveBeenCalledWith({ requestId: "req-1", decision: "deny" });
    expect(assign).toHaveBeenCalledWith("http://[::1]:48123/callback?error=access_denied&state=xyz");
  });

  it("ignores a second click while the first decision is in flight", async () => {
    mockStatus({ data: approval });
    const pending = deferred<AuthorizeDecisionResult>();
    const mutateAsync = vi.fn().mockReturnValue(pending.promise);
    mockDecision(mutateAsync);
    const view = render({ requestId: "req-1" });
    const first = decide(view, "approve");
    const second = decide(view, "deny");
    expect(mutateAsync).toHaveBeenCalledTimes(1);
    pending.resolve({ redirect_uri: callback });
    await Promise.all([first, second]);
    expect(assign).toHaveBeenCalledTimes(1);
    expect(assign).toHaveBeenCalledWith(callback);
  });

  it("stays closed once the page started leaving for the callback", async () => {
    mockStatus({ data: approval });
    const mutateAsync = vi.fn().mockResolvedValue({ redirect_uri: callback });
    mockDecision(mutateAsync);
    const view = render({ requestId: "req-1" });
    await decide(view, "approve");
    await decide(view, "deny");
    expect(mutateAsync).toHaveBeenCalledTimes(1);
    expect(assign).toHaveBeenCalledTimes(1);
  });

  it.each([
    "https://evil.example/callback?code=abc",
    "http://localhost:48123/callback?code=abc",
    "http://127.0.0.1:48123/other?code=abc",
    "http://127.0.0.1:48123/callback?code=abc#x",
    "",
  ])("refuses to open a redirect that is not a loopback callback: %j", async (redirect_uri) => {
    mockStatus({ data: approval });
    const mutateAsync = vi.fn().mockResolvedValue({ redirect_uri });
    const reset = mockDecision(mutateAsync);
    const view = render({ requestId: "req-1" });
    await decide(view, "approve");
    expect(assign).not.toHaveBeenCalled();
    const blocked = render({ requestId: "req-1" });
    expect(blocked.card?.title).toBe("Could not reach the CLI");
    expect(blocked.error?.message).toContain("not a local CLI listener");
    // The message never repeats the address the server sent.
    expect(blocked.error?.message).not.toContain("evil.example");
    expect(blocked.error?.message).not.toContain("code=abc");
    expect(blocked.error?.retryLabel).toBe("Check again");
    blocked.error?.onRetry?.();
    expect(reset).toHaveBeenCalledTimes(1);
    expect(render({ requestId: "req-1" }).approval?.request).toEqual(approval);
  });

  it("shows a failed decision and lets the user decide again", async () => {
    mockStatus({ data: approval });
    const failure = new CLIAuthError("network", "detail");
    const mutateAsync = vi.fn().mockRejectedValueOnce(failure).mockResolvedValueOnce({ redirect_uri: callback });
    mockDecision(mutateAsync);
    const view = render({ requestId: "req-1" });
    await decide(view, "approve");
    expect(assign).not.toHaveBeenCalled();
    expect(render({ requestId: "req-1" }).approval?.failure).toBe(failure);
    await decide(view, "deny");
    expect(mutateAsync).toHaveBeenCalledTimes(2);
    expect(mutateAsync).toHaveBeenLastCalledWith({ requestId: "req-1", decision: "deny" });
    expect(assign).toHaveBeenCalledWith(callback);
  });

  it("re-checks the request after a failed decision", async () => {
    const refetch = mockStatus({ data: approval });
    const reset = mockDecision(vi.fn().mockRejectedValue(new CLIAuthError("unauthorized", "detail")));
    const view = render({ requestId: "req-1" });
    await decide(view, "approve");
    const failed = render({ requestId: "req-1" });
    expect(failed.approval?.failure).toBeInstanceOf(CLIAuthError);
    failed.approval?.onRecheck?.();
    expect(reset).toHaveBeenCalledTimes(1);
    expect(refetch).toHaveBeenCalledTimes(1);
    expect(render({ requestId: "req-1" }).approval?.failure).toBeUndefined();
  });
});
