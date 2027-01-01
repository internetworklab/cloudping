import { isValidElement, type ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from "vitest";
import {
  CLIAuthError,
  useDeviceDecision,
  useDeviceStatus,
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
import { DeviceCodeForm, type DeviceCodeFormProps } from "@/components/auth/DeviceCodeForm";
import { ProviderOptions, type ProviderOptionsProps } from "@/components/auth/ProviderOptions";
import type { HookRuntime } from "../../__tests__/hook-runtime";
import { DeviceFlow, deviceView, type DeviceFlowProps } from "../DeviceFlow";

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
    form: null as DeviceCodeFormProps | null,
  },
  clicks: [] as { label: string; onClick: () => void; disabled?: boolean }[],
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
  return { ...actual, useDeviceStatus: vi.fn(), useDeviceDecision: vi.fn() };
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

vi.mock("@/components/auth/DeviceCodeForm", () => ({
  DeviceCodeForm: (props: DeviceCodeFormProps) => {
    mocks.captured.form = props;
    return null;
  },
}));

const recorders = new Set<unknown>([AuthCard, AuthLoading, AuthError, AuthNotice, ApprovalPanel, ProviderOptions, DeviceCodeForm]);

// Hands the element tree to the recording children and notes the plain buttons of the flow
// ("Use a different code"); nothing else is rendered.
function expand(node: ReactNode): void {
  if (Array.isArray(node)) {
    node.forEach(expand);
    return;
  }
  if (!isValidElement(node)) return;
  const { type, props } = node;
  const { children, onClick, disabled } = props as { children?: ReactNode; onClick?: () => void; disabled?: boolean };
  if (typeof type === "function" && recorders.has(type)) (type as (props: unknown) => null)(props);
  else if (typeof onClick === "function" && typeof children === "string") mocks.clicks.push({ label: children, onClick, disabled });
  expand(children);
}

function runtime(): HookRuntime {
  if (mocks.runtime === null) throw new Error("The React mock is not installed");
  return mocks.runtime;
}

type View = typeof mocks.captured & { clicks: typeof mocks.clicks };

/** Runs the flow with the state it has so far and returns what the children received. */
function render(props: DeviceFlowProps): View {
  for (const key of Object.keys(mocks.captured) as (keyof typeof mocks.captured)[]) mocks.captured[key] = null;
  mocks.clicks = [];
  expand(runtime().render(DeviceFlow, props));
  return { ...mocks.captured, clicks: mocks.clicks };
}

function useAnotherCode(view: View): void {
  const button = view.clicks.find(({ label }) => label === "Use a different code");
  if (!button) throw new Error("no \"Use a different code\" button on this view");
  button.onClick();
}

type StatusQuery = ReturnType<typeof useDeviceStatus>;
type DecisionMutation = ReturnType<typeof useDeviceDecision>;

function mockStatus(overrides: Partial<StatusQuery> = {}): Mock {
  const refetch = vi.fn().mockResolvedValue(undefined);
  vi.mocked(useDeviceStatus).mockReturnValue({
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
  vi.mocked(useDeviceDecision).mockReturnValue({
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
const INVALID_CODE = "Enter the code from terminal: 4–32 letters or digits, hyphens allowed.";

let assign: Mock;
let replaceState: Mock;

beforeEach(() => {
  runtime().reset();
  assign = vi.fn();
  replaceState = vi.fn();
  vi.stubGlobal("window", { location: { assign }, history: { replaceState } });
  // Every render needs a decision mutation; the decision tests replace this one.
  mockDecision(vi.fn().mockResolvedValue(undefined));
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.mocked(useDeviceStatus).mockReset();
  vi.mocked(useDeviceDecision).mockReset();
});

describe("deviceView", () => {
  it("asks for a code until one is submitted", () => {
    expect(deviceView(null, { data: approval, isError: false, error: null })).toEqual({ kind: "entry" });
  });

  it("loads until the query has an answer or a failure", () => {
    expect(deviceView("WDJB-MJHT", { isError: false, error: null })).toEqual({ kind: "loading", code: "WDJB-MJHT" });
  });

  it("explains a failed load", () => {
    expect(deviceView("WDJB-MJHT", { isError: true, error: new CLIAuthError("invalid", "detail") })).toEqual({
      kind: "error",
      code: "WDJB-MJHT",
      message: "This code was not recognized. Check the code from terminal and try again.",
    });
  });

  it("keeps a loaded state while a background refresh fails", () => {
    expect(deviceView("WDJB-MJHT", { data: approval, isError: true, error: new CLIAuthError("server", "detail") })).toEqual({
      kind: "request",
      code: "WDJB-MJHT",
      request: approval,
    });
  });
});

describe("DeviceFlow code entry", () => {
  it("asks for a code when the URL has none", () => {
    mockStatus();
    const view = render({ initialUserCode: null });
    expect(view.card?.title).toBe("Enter the code from terminal");
    expect(view.form?.value).toBe("");
    expect(view.form?.error).toBeNull();
    expect(view.form?.autoFocus).toBe(true);
    expect(useDeviceStatus).toHaveBeenLastCalledWith(null);
  });

  it("looks up the code from the URL in upper case", () => {
    mockStatus();
    const view = render({ initialUserCode: "wdjb-mjht" });
    expect(useDeviceStatus).toHaveBeenLastCalledWith("WDJB-MJHT");
    expect(view.form).toBeNull();
    expect(view.loading?.label).toBe("Checking the code…");
  });

  it("shows an unusable code from the URL for correction", () => {
    mockStatus();
    const view = render({ initialUserCode: "ab!" });
    expect(view.form?.value).toBe("AB!");
    expect(view.form?.error).toBe(INVALID_CODE);
    expect(useDeviceStatus).toHaveBeenLastCalledWith(null);
  });

  it("upper-cases what the user types", () => {
    mockStatus();
    render({ initialUserCode: null }).form?.onChange("wdjb");
    expect(render({ initialUserCode: null }).form?.value).toBe("WDJB");
  });

  it("keeps an unusable code out of the lookup", () => {
    mockStatus();
    render({ initialUserCode: null }).form?.onChange("ab");
    render({ initialUserCode: null }).form?.onSubmit();
    const invalid = render({ initialUserCode: null });
    expect(invalid.form?.value).toBe("AB");
    expect(invalid.form?.error).toBe(INVALID_CODE);
    expect(useDeviceStatus).toHaveBeenLastCalledWith(null);
    // Correcting the code clears the message.
    invalid.form?.onChange("WDJB-MJHT");
    expect(render({ initialUserCode: null }).form?.error).toBeNull();
  });

  it("looks up a submitted code and keeps it in the address bar", () => {
    mockStatus();
    render({ initialUserCode: null }).form?.onChange("  wdjb-mjht ");
    const typed = render({ initialUserCode: null });
    expect(typed.form?.value).toBe("WDJB-MJHT");
    typed.form?.onSubmit();
    expect(replaceState).toHaveBeenCalledWith(null, "", "/login/device?user_code=WDJB-MJHT");
    // The next render asks about the submitted code and leaves the form behind.
    expect(render({ initialUserCode: null }).form).toBeNull();
    expect(useDeviceStatus).toHaveBeenLastCalledWith("WDJB-MJHT");
  });

  it("asks once when the same code is submitted twice", async () => {
    const refetch = mockStatus({ data: { status: "login_required", client_id: "cloudping-cli", scope: "cloudping" } });
    useAnotherCode(render({ initialUserCode: "WDJB-MJHT" }));
    const view = render({ initialUserCode: "WDJB-MJHT" });
    expect(view.form?.value).toBe("WDJB-MJHT");
    view.form?.onSubmit();
    view.form?.onSubmit();
    expect(refetch).toHaveBeenCalledTimes(1);
    // The lookup settled, so a later submit of the same code is a new lookup.
    await new Promise((resolve) => setTimeout(resolve, 0));
    view.form?.onSubmit();
    expect(refetch).toHaveBeenCalledTimes(2);
  });
});

describe("DeviceFlow states", () => {
  it("shows a failed lookup with Retry and a way back to the code field", () => {
    const refetch = mockStatus({ isError: true, error: new CLIAuthError("network", "detail"), isFetching: true });
    const view = render({ initialUserCode: "WDJB-MJHT" });
    expect(view.error?.message).toBe("Could not reach the server. Check your connection and try again.");
    expect(view.error?.retrying).toBe(true);
    view.error?.onRetry?.();
    expect(refetch).toHaveBeenCalledTimes(1);
    useAnotherCode(view);
    expect(render({ initialUserCode: "WDJB-MJHT" }).form?.value).toBe("WDJB-MJHT");
  });

  it("sends the sign-in back to the same grant without browser storage", () => {
    mockStatus({ data: { status: "login_required", client_id: "cloudping-cli", scope: "cloudping" } });
    const view = render({ initialUserCode: "wdjb-mjht" });
    expect(view.card?.title).toBe("Sign in to CloudPing");
    expect(view.card?.description).toBe("Sign in to continue with the code WDJB-MJHT.");
    expect(view.providers?.returnTo).toBe("/login/device?user_code=WDJB-MJHT");
    expect(view.approval).toBeNull();
    useAnotherCode(view);
    expect(render({ initialUserCode: "wdjb-mjht" }).form?.value).toBe("WDJB-MJHT");
  });

  it("shows the code, the client and the scope on the approval page", () => {
    mockStatus({ data: approval });
    const view = render({ initialUserCode: "WDJB-MJHT" });
    expect(view.card?.title).toBe("Authorize CloudPing CLI");
    expect(view.approval?.flow).toBe("device");
    expect(view.approval?.code).toBe("WDJB-MJHT");
    expect(view.approval?.request).toEqual(approval);
    expect(view.approval?.pending).toBeNull();
    expect(view.approval?.failure).toBeUndefined();
  });

  it.each([
    ["completed", "You are signed in", "success"],
    ["denied", "Request denied", "info"],
    ["expired", "This code has expired", "warning"],
  ] as const)("shows the %s state without any action", (status, title, severity) => {
    mockStatus({ data: { status, client_id: "cloudping-cli", scope: "cloudping" } });
    const view = render({ initialUserCode: "WDJB-MJHT" });
    expect(view.card?.title).toBe(title);
    expect(view.notice?.severity).toBe(severity);
    expect(view.approval).toBeNull();
    expect(view.providers).toBeNull();
    // Nothing is ever handed to another page: the CLI polls the Hub on its own.
    expect(assign).not.toHaveBeenCalled();
  });
});

describe("DeviceFlow decision", () => {
  const decide = (view: View, choice: CLIAuthDecision) => Promise.resolve(view.approval?.onDecide(choice));

  it("tells the user to return to the terminal after an approval", async () => {
    mockStatus({ data: approval });
    const mutateAsync = vi.fn().mockResolvedValue(undefined);
    mockDecision(mutateAsync);
    const view = render({ initialUserCode: "WDJB-MJHT" });
    await decide(view, "approve");
    expect(mutateAsync).toHaveBeenCalledTimes(1);
    expect(mutateAsync).toHaveBeenCalledWith({ userCode: "WDJB-MJHT", decision: "approve" });
    const done = render({ initialUserCode: "WDJB-MJHT" });
    expect(done.card?.title).toBe("You are signed in");
    expect(done.notice?.title).toBe("The CLI is authorized");
    expect(done.notice?.children).toBe("Return to your terminal; it has what it needs. You can close this page.");
    expect(assign).not.toHaveBeenCalled();
  });

  it("shows the denied state after a denial", async () => {
    mockStatus({ data: approval });
    const mutateAsync = vi.fn().mockResolvedValue(undefined);
    mockDecision(mutateAsync);
    const view = render({ initialUserCode: "WDJB-MJHT" });
    await decide(view, "deny");
    expect(mutateAsync).toHaveBeenCalledWith({ userCode: "WDJB-MJHT", decision: "deny" });
    const denied = render({ initialUserCode: "WDJB-MJHT" });
    expect(denied.card?.title).toBe("Request denied");
    expect(denied.notice?.severity).toBe("info");
  });

  it("ignores a second click while the first decision is in flight", async () => {
    mockStatus({ data: approval });
    const pending = deferred<void>();
    const mutateAsync = vi.fn().mockReturnValue(pending.promise);
    mockDecision(mutateAsync);
    const view = render({ initialUserCode: "WDJB-MJHT" });
    const first = decide(view, "approve");
    const second = decide(view, "deny");
    expect(mutateAsync).toHaveBeenCalledTimes(1);
    pending.resolve();
    await Promise.all([first, second]);
    expect(render({ initialUserCode: "WDJB-MJHT" }).card?.title).toBe("You are signed in");
  });

  it("rejects switching and submitting B while a deferred decision for A is pending", async () => {
    mockStatus({ data: approval });
    const pending = deferred<void>();
    const mutateAsync = vi.fn().mockReturnValue(pending.promise);
    mockDecision(mutateAsync);

    render({ initialUserCode: null }).form?.onChange("WDJB-MJHT");
    const typed = render({ initialUserCode: null });
    typed.form?.onSubmit();
    const first = decide(render({ initialUserCode: null }), "approve");

    const during = render({ initialUserCode: null });
    expect(during.approval?.code).toBe("WDJB-MJHT");
    expect(during.approval?.pending).toBe("approve");
    expect(during.clicks.find(({ label }) => label === "Use a different code")?.disabled).toBe(true);

    // Exercise stale handlers too: disabling the visible controls is not the only line of defence.
    useAnotherCode(during);
    typed.form?.onChange("ABCD-EFGH");
    typed.form?.onSubmit();
    const afterSwitchAttempt = render({ initialUserCode: null });
    expect(afterSwitchAttempt.form).toBeNull();
    expect(afterSwitchAttempt.approval?.code).toBe("WDJB-MJHT");
    expect(useDeviceStatus).toHaveBeenLastCalledWith("WDJB-MJHT");

    await decide(afterSwitchAttempt, "deny");
    expect(mutateAsync).toHaveBeenCalledTimes(1);
    pending.resolve();
    await first;

    const done = render({ initialUserCode: null });
    expect(done.card?.title).toBe("You are signed in");
    expect(useDeviceStatus).toHaveBeenLastCalledWith("WDJB-MJHT");
    expect(replaceState).toHaveBeenCalledTimes(1);
    expect(replaceState).toHaveBeenCalledWith(null, "", "/login/device?user_code=WDJB-MJHT");
  });

  it("shows a failed decision and lets the user decide again", async () => {
    mockStatus({ data: approval });
    const failure = new CLIAuthError("stale", "detail");
    const mutateAsync = vi.fn().mockRejectedValueOnce(failure).mockResolvedValueOnce(undefined);
    mockDecision(mutateAsync);
    const view = render({ initialUserCode: "WDJB-MJHT" });
    await decide(view, "approve");
    expect(render({ initialUserCode: "WDJB-MJHT" }).approval?.failure).toBe(failure);
    await decide(view, "deny");
    expect(mutateAsync).toHaveBeenCalledTimes(2);
    expect(render({ initialUserCode: "WDJB-MJHT" }).card?.title).toBe("Request denied");
  });

  it("re-checks the grant after a failed decision", async () => {
    const refetch = mockStatus({ data: approval });
    const reset = mockDecision(vi.fn().mockRejectedValue(new CLIAuthError("unauthorized", "detail")));
    const view = render({ initialUserCode: "WDJB-MJHT" });
    await decide(view, "approve");
    const failed = render({ initialUserCode: "WDJB-MJHT" });
    expect(failed.approval?.failure).toBeInstanceOf(CLIAuthError);
    failed.approval?.onRecheck?.();
    expect(reset).toHaveBeenCalledTimes(1);
    expect(refetch).toHaveBeenCalledTimes(1);
    expect(render({ initialUserCode: "WDJB-MJHT" }).approval?.failure).toBeUndefined();
  });

  it("drops a failed decision when the user switches to another code", async () => {
    mockStatus({ data: approval });
    mockDecision(vi.fn().mockRejectedValue(new CLIAuthError("network", "detail")));
    const view = render({ initialUserCode: "WDJB-MJHT" });
    await decide(view, "approve");
    useAnotherCode(render({ initialUserCode: "WDJB-MJHT" }));
    const editing = render({ initialUserCode: "WDJB-MJHT" });
    expect(editing.form?.value).toBe("WDJB-MJHT");
    expect(editing.approval).toBeNull();
    editing.form?.onChange("abcd-efgh");
    render({ initialUserCode: "WDJB-MJHT" }).form?.onSubmit();
    render({ initialUserCode: "WDJB-MJHT" });
    expect(useDeviceStatus).toHaveBeenLastCalledWith("ABCD-EFGH");
    expect(replaceState).toHaveBeenCalledWith(null, "", "/login/device?user_code=ABCD-EFGH");
  });
});
