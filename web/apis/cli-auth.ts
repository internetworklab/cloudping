import { useMutation, useQuery, type UseMutationResult, type UseQueryResult } from "@tanstack/react-query";

// The Hub is its own OAuth authorization server. These helpers only read the state of one CLI
// sign-in request and send the user's decision back; no token ever reaches the browser.

/** The CLI is a public client with a fixed id, which the Hub reports back on every status. */
export const CLI_AUTH_CLIENT_ID = "cloudping-cli";

/** Static routes of the two CLI sign-in pages; also the `return_to` targets of the SSO round trip. */
export const AUTHORIZE_PAGE_PATH = "/login/authorize";
export const DEVICE_PAGE_PATH = "/login/device";

export const AUTHORIZE_STATUS_URL = "/api/oauth/authorize";
export const AUTHORIZE_DECISION_URL = "/api/oauth/authorize/decision";
export const DEVICE_STATUS_URL = "/api/oauth/device";
export const DEVICE_DECISION_URL = "/api/oauth/device/decision";

export const AUTHORIZE_REQUEST_ID_MAX_LENGTH = 256;
export const USER_CODE_MIN_LENGTH = 4;
export const USER_CODE_MAX_LENGTH = 32;
/** Long enough for a code plus its error description, short enough to drop a runaway body. */
export const REDIRECT_URI_MAX_LENGTH = 4096;

export type CLIAuthStatus = "login_required" | "approval_required" | "completed" | "denied" | "expired";
export type CLIAuthDecision = "approve" | "deny";
export type CLIAuthFlow = "authorize" | "device";

export interface CLIAuthRequest {
  status: CLIAuthStatus;
  /** Public client id of the CLI; "" when the Hub sent none. */
  client_id: string;
  /** Requested scope; "" when the Hub sent none. */
  scope: string;
}

export interface AuthorizeDecisionInput {
  requestId: string;
  decision: CLIAuthDecision;
}

export interface DeviceDecisionInput {
  userCode: string;
  decision: CLIAuthDecision;
}

export interface AuthorizeDecisionResult {
  /** Where the CLI listens for the result; only a loopback callback is ever opened. */
  redirect_uri: string;
}

/**
 * - `invalid`: the Hub does not know the request id or code (400, 404).
 * - `stale`: the request was already answered or has expired (409, 410).
 * - `unauthorized`: the Hub session is gone (401, 403).
 */
export type CLIAuthErrorKind = "network" | "invalid" | "stale" | "unauthorized" | "server" | "malformed";

/** A failed CLI authorization call, classified so the pages can say what the user can do next. */
export class CLIAuthError extends Error {
  readonly kind: CLIAuthErrorKind;

  constructor(kind: CLIAuthErrorKind, message: string) {
    super(message);
    this.name = "CLIAuthError";
    this.kind = kind;
  }
}

const STATUSES: readonly string[] = ["login_required", "approval_required", "completed", "denied", "expired"];

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}

function text(value: unknown): string {
  return typeof value === "string" ? value : "";
}

function malformed(what: string): CLIAuthError {
  return new CLIAuthError("malformed", `Malformed ${what}`);
}

/** Maps the frozen status body; anything but a known status is a load failure. */
export function parseCLIAuthRequest(body: unknown): CLIAuthRequest {
  if (!isRecord(body)) throw malformed("CLI authorization response");
  const status = body["status"];
  if (typeof status !== "string" || !STATUSES.includes(status)) throw malformed("CLI authorization response");
  return { status: status as CLIAuthStatus, client_id: text(body["client_id"]), scope: text(body["scope"]) };
}

/** A decision without a redirect target cannot reach the CLI, so it is a malformed response. */
export function parseAuthorizeDecision(body: unknown): AuthorizeDecisionResult {
  if (!isRecord(body) || typeof body["redirect_uri"] !== "string" || body["redirect_uri"].length === 0) {
    throw malformed("authorization decision response");
  }
  return { redirect_uri: body["redirect_uri"] };
}

/**
 * The request id is only ever url-encoded into a query, so this just rejects empty, oversized or
 * unprintable input. It is never logged or displayed.
 */
export function normalizeRequestId(raw: string | null | undefined): string | null {
  if (typeof raw !== "string") return null;
  const value = raw.trim();
  if (value.length === 0 || value.length > AUTHORIZE_REQUEST_ID_MAX_LENGTH) return null;
  return /[\u0000-\u0020\u007f]/.test(value) ? null : value;
}

const USER_CODE_PATTERN = /^[A-Z0-9]+(?:-[A-Z0-9]+)*$/;

/** What the user typed, trimmed and upper-cased; hyphens are kept exactly as typed. */
export function formatUserCode(raw: string): string {
  return raw.trim().toUpperCase();
}

export function isValidUserCode(code: string): boolean {
  return code.length >= USER_CODE_MIN_LENGTH && code.length <= USER_CODE_MAX_LENGTH && USER_CODE_PATTERN.test(code);
}

/** The user code to ask the Hub about, or null when the input cannot be one. */
export function normalizeUserCode(raw: string | null | undefined): string | null {
  if (typeof raw !== "string") return null;
  const code = formatUserCode(raw);
  return isValidUserCode(code) ? code : null;
}

function withQuery(path: string, name: string, value: string): string {
  return `${path}?${new URLSearchParams({ [name]: value }).toString()}`;
}

export function authorizeStatusURL(requestId: string): string {
  return withQuery(AUTHORIZE_STATUS_URL, "request_id", requestId);
}

export function deviceStatusURL(userCode: string): string {
  return withQuery(DEVICE_STATUS_URL, "user_code", userCode);
}

/** Where the Hub sends the browser back after a successful SSO sign-in. */
export function authorizeReturnTo(requestId: string): string {
  return withQuery(AUTHORIZE_PAGE_PATH, "request_id", requestId);
}

/** Carries the grant in the URL, so a sign-in round trip needs no browser storage. */
export function deviceReturnTo(userCode: string): string {
  return withQuery(DEVICE_PAGE_PATH, "user_code", userCode);
}

// Never an actual origin: a path that resolves anywhere else is not a Hub path.
const HUB_ORIGIN_PROBE = "https://hub.invalid";

function isHubRelativePath(value: string): boolean {
  if (!value.startsWith("/")) return false;
  try {
    // The URL parser also rejects the "//host" and "/\host" forms that would leave the Hub.
    return new URL(value, HUB_ORIGIN_PROBE).origin === HUB_ORIGIN_PROBE;
  } catch {
    return false;
  }
}

/**
 * The provider start path with `return_to` added, or null when either value is not a Hub
 * same-origin path. An existing `return_to` on the start URL is replaced.
 */
export function buildProviderStartURL(startURL: string, returnTo: string): string | null {
  if (!isHubRelativePath(startURL) || !isHubRelativePath(returnTo)) return null;
  const url = new URL(startURL, HUB_ORIGIN_PROBE);
  url.searchParams.set("return_to", returnTo);
  return `${url.pathname}${url.search}${url.hash}`;
}

// Only a loopback IP literal with an explicit port is a CLI listener (RFC 8252); a host name,
// userinfo or any other authority is not.
const LOOPBACK_AUTHORITY = /^(?:127\.0\.0\.1|\[::1\]):(\d{1,5})$/;
const LOOPBACK_HOSTS = new Set(["127.0.0.1", "[::1]"]);
// Authority, path, query and fragment are split on the raw string so dot-segments, an empty
// userinfo and an empty fragment cannot hide behind the URL parser's normalization.
const REDIRECT_SHAPE = /^http:\/\/([^/?#]+)(\/[^?#]*)?(\?[^#]*)?(#.*)?$/i;

/**
 * The only URL the authorize page may navigate to: http, a loopback IP literal with a valid port,
 * the exact path /callback, no userinfo and no fragment. Returns the normalized URL, or null.
 * The query carries the authorization code and is never logged or displayed.
 */
export function validateLoopbackRedirectURI(value: unknown): string | null {
  if (typeof value !== "string" || value.length === 0 || value.length > REDIRECT_URI_MAX_LENGTH) return null;
  // Control characters and spaces never belong in a URL the page is about to open.
  if (/[\u0000-\u0020\u007f]/.test(value)) return null;
  const shape = REDIRECT_SHAPE.exec(value);
  if (shape === null) return null;
  const [, authority, path = "", , fragment] = shape;
  if (fragment !== undefined || path !== "/callback") return null;
  const port = LOOPBACK_AUTHORITY.exec(authority);
  if (port === null) return null;
  const portNumber = Number(port[1]);
  if (!Number.isInteger(portNumber) || portNumber < 1 || portNumber > 65535) return null;
  try {
    // What the browser will actually request must satisfy the same rules as the raw string.
    const url = new URL(value);
    const sameTarget =
      url.protocol === "http:" &&
      LOOPBACK_HOSTS.has(url.hostname) &&
      url.pathname === "/callback" &&
      url.username === "" &&
      url.password === "" &&
      url.hash === "";
    return sameTarget ? url.href : null;
  } catch {
    return null;
  }
}

function isAbortError(error: unknown): boolean {
  return error instanceof Error && error.name === "AbortError";
}

function errorForStatus(action: string, status: number): CLIAuthError {
  const kind: CLIAuthErrorKind =
    status === 400 || status === 404
      ? "invalid"
      : status === 409 || status === 410
        ? "stale"
        : status === 401 || status === 403
          ? "unauthorized"
          : "server";
  return new CLIAuthError(kind, `${action}: HTTP ${status}`);
}

interface SendOptions {
  method?: "GET" | "POST";
  /** JSON body; also sets the Content-Type the Hub expects. */
  json?: unknown;
  signal?: AbortSignal;
}

async function send(url: string, action: string, options: SendOptions = {}): Promise<Response> {
  const headers: Record<string, string> = { Accept: "application/json" };
  let body: string | undefined;
  if (options.json !== undefined) {
    headers["Content-Type"] = "application/json";
    body = JSON.stringify(options.json);
  }
  let response: Response;
  try {
    response = await fetch(url, {
      method: options.method ?? "GET",
      cache: "no-store",
      // The Hub session cookie travels with the decision; never widen this to "include".
      credentials: "same-origin",
      headers,
      body,
      signal: options.signal,
    });
  } catch (error) {
    // A cancelled query stays cancelled: let the abort reach TanStack Query untouched.
    if (isAbortError(error)) throw error;
    throw new CLIAuthError("network", `${action}: ${error instanceof Error ? error.message : "request failed"}`);
  }
  if (!response.ok) throw errorForStatus(action, response.status);
  return response;
}

async function sendJSON(url: string, action: string, options: SendOptions = {}): Promise<unknown> {
  const response = await send(url, action, options);
  try {
    return (await response.json()) as unknown;
  } catch {
    throw new CLIAuthError("malformed", `${action}: response is not JSON`);
  }
}

export async function fetchAuthorizeStatus(requestId: string, signal?: AbortSignal): Promise<CLIAuthRequest> {
  const id = normalizeRequestId(requestId);
  if (id === null) throw new CLIAuthError("invalid", "Invalid authorization request id");
  const body = await sendJSON(authorizeStatusURL(id), "Failed to load the authorization request", { signal });
  return parseCLIAuthRequest(body);
}

export async function fetchDeviceStatus(userCode: string, signal?: AbortSignal): Promise<CLIAuthRequest> {
  const code = normalizeUserCode(userCode);
  if (code === null) throw new CLIAuthError("invalid", "Invalid user code");
  const body = await sendJSON(deviceStatusURL(code), "Failed to load the device request", { signal });
  return parseCLIAuthRequest(body);
}

export async function postAuthorizeDecision(input: AuthorizeDecisionInput): Promise<AuthorizeDecisionResult> {
  const requestId = normalizeRequestId(input.requestId);
  if (requestId === null) throw new CLIAuthError("invalid", "Invalid authorization request id");
  const body = await sendJSON(AUTHORIZE_DECISION_URL, "Failed to submit the authorization decision", {
    method: "POST",
    json: { request_id: requestId, decision: input.decision },
  });
  return parseAuthorizeDecision(body);
}

/** The Hub answers a device decision with any 2xx; its body carries nothing the page needs. */
export async function postDeviceDecision(input: DeviceDecisionInput): Promise<void> {
  const userCode = normalizeUserCode(input.userCode);
  if (userCode === null) throw new CLIAuthError("invalid", "Invalid user code");
  await send(DEVICE_DECISION_URL, "Failed to submit the device decision", {
    method: "POST",
    json: { user_code: userCode, decision: input.decision },
  });
}

export function cliAuthStatusQueryKey(flow: CLIAuthFlow, value: string) {
  return ["cli-auth", flow, value] as const;
}

/** State of one authorization request; disabled until the page has a usable request id. */
export function useAuthorizeStatus(requestId: string | null): UseQueryResult<CLIAuthRequest, CLIAuthError> {
  return useQuery<CLIAuthRequest, CLIAuthError>({
    queryKey: cliAuthStatusQueryKey("authorize", requestId ?? ""),
    queryFn: ({ signal }) => fetchAuthorizeStatus(requestId ?? "", signal),
    enabled: requestId !== null,
    // The page offers its own Retry; a decision is never repeated automatically.
    retry: false,
    // A tab that comes back from the terminal may find the request completed or expired meanwhile.
    refetchOnWindowFocus: true,
    // Never wait for the browser to report connectivity: a lookup the user asked for must either
    // run or fail now, so the page can show its error state.
    networkMode: "always",
  });
}

/** State of one device grant; disabled until the user submitted a usable code. */
export function useDeviceStatus(userCode: string | null): UseQueryResult<CLIAuthRequest, CLIAuthError> {
  return useQuery<CLIAuthRequest, CLIAuthError>({
    queryKey: cliAuthStatusQueryKey("device", userCode ?? ""),
    queryFn: ({ signal }) => fetchDeviceStatus(userCode ?? "", signal),
    enabled: userCode !== null,
    retry: false,
    refetchOnWindowFocus: true,
    networkMode: "always",
  });
}

export function useAuthorizeDecision(): UseMutationResult<AuthorizeDecisionResult, CLIAuthError, AuthorizeDecisionInput> {
  return useMutation<AuthorizeDecisionResult, CLIAuthError, AuthorizeDecisionInput>({
    mutationFn: postAuthorizeDecision,
    retry: false,
    networkMode: "always",
  });
}

export function useDeviceDecision(): UseMutationResult<void, CLIAuthError, DeviceDecisionInput> {
  return useMutation<void, CLIAuthError, DeviceDecisionInput>({
    mutationFn: postDeviceDecision,
    retry: false,
    networkMode: "always",
  });
}

export function toCLIAuthError(error: unknown): CLIAuthError {
  if (error instanceof CLIAuthError) return error;
  return new CLIAuthError("network", error instanceof Error ? error.message : "Request failed");
}

/** User-facing text for a failed call. It never repeats the request id, the code or a URL. */
export function describeCLIAuthError(error: unknown, flow: CLIAuthFlow): string {
  switch (toCLIAuthError(error).kind) {
    case "network":
      return "Could not reach the server. Check your connection and try again.";
    case "server":
      return "The server could not complete the request. Try again in a moment.";
    case "malformed":
      return "The server returned an unexpected response. Try again in a moment.";
    case "unauthorized":
      return "Your sign-in session is no longer valid. Sign in again to continue.";
    case "stale":
      return flow === "authorize"
        ? "This request has already been answered or has expired."
        : "This code has already been answered or has expired.";
    case "invalid":
    default:
      return flow === "authorize"
        ? "This authorization request was not found. Start the sign-in again from your terminal."
        : "This code was not recognized. Check the code from terminal and try again.";
  }
}

/** How the approval page names the requesting client. */
export function cliClientLabel(clientId: string, siteName: string): string {
  if (clientId === CLI_AUTH_CLIENT_ID) return `${siteName} CLI`;
  return clientId.length > 0 ? clientId : "An unknown application";
}
