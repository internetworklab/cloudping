import { useMutation, useQuery } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  AUTHORIZE_REQUEST_ID_MAX_LENGTH,
  CLIAuthError,
  REDIRECT_URI_MAX_LENGTH,
  USER_CODE_MAX_LENGTH,
  authorizeReturnTo,
  authorizeStatusURL,
  buildProviderStartURL,
  cliAuthStatusQueryKey,
  cliClientLabel,
  describeCLIAuthError,
  deviceReturnTo,
  deviceStatusURL,
  fetchAuthorizeStatus,
  fetchDeviceStatus,
  formatUserCode,
  isValidUserCode,
  normalizeRequestId,
  normalizeUserCode,
  parseAuthorizeDecision,
  parseCLIAuthRequest,
  postAuthorizeDecision,
  postDeviceDecision,
  toCLIAuthError,
  useAuthorizeDecision,
  useAuthorizeStatus,
  useDeviceDecision,
  useDeviceStatus,
  validateLoopbackRedirectURI,
  type AuthorizeDecisionInput,
  type AuthorizeDecisionResult,
  type CLIAuthErrorKind,
  type CLIAuthRequest,
  type DeviceDecisionInput,
} from "../cli-auth";

// The hooks only need React to run, so useQuery and useMutation are the only stubs in this file.
vi.mock("@tanstack/react-query", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@tanstack/react-query")>();
  return { ...actual, useQuery: vi.fn(() => ({})), useMutation: vi.fn(() => ({})) };
});

// Control characters are built, not spelled out, so the cases stay readable.
const NUL = String.fromCharCode(0);
const DEL = String.fromCharCode(127);

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

async function failureOf(promise: Promise<unknown>): Promise<CLIAuthError> {
  try {
    await promise;
  } catch (error) {
    return error as CLIAuthError;
  }
  throw new Error("expected the call to fail");
}

async function kindOf(promise: Promise<unknown>): Promise<CLIAuthErrorKind> {
  return (await failureOf(promise)).kind;
}

function lastCall(mock: { mock: { calls: unknown[][] } }): unknown[] {
  return mock.mock.calls[mock.mock.calls.length - 1];
}

interface StatusQueryOptions {
  queryKey: readonly unknown[];
  queryFn: (context: { signal: AbortSignal }) => Promise<CLIAuthRequest>;
  enabled: boolean;
  retry: boolean;
  refetchOnWindowFocus: boolean;
  networkMode: string;
}

function statusOptions(): StatusQueryOptions {
  return lastCall(vi.mocked(useQuery))[0] as unknown as StatusQueryOptions;
}

function mutationFn<TInput, TResult>(mock: { mock: { calls: unknown[][] } }): (input: TInput) => Promise<TResult> {
  const options = lastCall(mock)[0] as { mutationFn: (input: TInput) => Promise<TResult> };
  return options.mutationFn;
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.mocked(useQuery).mockClear();
  vi.mocked(useMutation).mockClear();
});

describe("normalizeRequestId", () => {
  it("keeps a printable id and trims it", () => {
    expect(normalizeRequestId("  6H8zQ0kP2vR9tXwY3aBc7g  ")).toBe("6H8zQ0kP2vR9tXwY3aBc7g");
    // The Hub issues 22 base64url characters; the page only has to pass them through.
    expect(normalizeRequestId("AbC-_1234567890abcdefgh")).toBe("AbC-_1234567890abcdefgh");
  });

  it.each([null, undefined, "", "   ", "\t\n"])("rejects an absent or blank id: %j", (raw) => {
    expect(normalizeRequestId(raw)).toBeNull();
  });

  it("rejects an oversized id", () => {
    expect(normalizeRequestId("a".repeat(AUTHORIZE_REQUEST_ID_MAX_LENGTH))).toHaveLength(AUTHORIZE_REQUEST_ID_MAX_LENGTH);
    expect(normalizeRequestId("a".repeat(AUTHORIZE_REQUEST_ID_MAX_LENGTH + 1))).toBeNull();
  });

  it.each(["bad id", "bad\tid", "bad\nid", `bad${NUL}id`, `bad${DEL}id`, "a b"])("rejects unprintable input: %j", (raw) => {
    expect(normalizeRequestId(raw)).toBeNull();
  });
});

describe("user code", () => {
  it("upper-cases and trims what the user typed, keeping hyphens", () => {
    expect(formatUserCode("  wdjb-mjht ")).toBe("WDJB-MJHT");
    expect(formatUserCode("wdjbmjht")).toBe("WDJBMJHT");
    expect(formatUserCode("wdjb mjht")).toBe("WDJB MJHT");
    expect(formatUserCode("")).toBe("");
  });

  it("accepts what the Hub issues, with or without the hyphen", () => {
    expect(normalizeUserCode("wdjb-mjht")).toBe("WDJB-MJHT");
    expect(normalizeUserCode("WDJBMJHT")).toBe("WDJBMJHT");
    expect(normalizeUserCode(" WDJB-MJHT ")).toBe("WDJB-MJHT");
    expect(isValidUserCode("ABCD")).toBe(true);
    expect(isValidUserCode("AB-CD-EF")).toBe(true);
    expect(isValidUserCode("2".repeat(USER_CODE_MAX_LENGTH))).toBe(true);
  });

  it.each([
    "",
    "ABC",
    "2".repeat(USER_CODE_MAX_LENGTH + 1),
    "AB--CD",
    "-ABCD",
    "ABCD-",
    "AB CD",
    "AB_CD",
    "AB.CD",
    "AB/CD",
    "AB+CD",
    "AB\nCD",
    "<script>",
  ])("rejects input that cannot be a user code: %j", (raw) => {
    expect(normalizeUserCode(raw)).toBeNull();
  });

  it("rejects an absent code", () => {
    expect(normalizeUserCode(null)).toBeNull();
    expect(normalizeUserCode(undefined)).toBeNull();
  });
});

describe("URLs", () => {
  it("builds the status and return URLs with an url-encoded value", () => {
    expect(authorizeStatusURL("AbC-_1234567890abcdefgh")).toBe("/api/oauth/authorize?request_id=AbC-_1234567890abcdefgh");
    expect(deviceStatusURL("WDJB-MJHT")).toBe("/api/oauth/device?user_code=WDJB-MJHT");
    expect(authorizeReturnTo("AbC-_1234567890abcdefgh")).toBe("/login/authorize?request_id=AbC-_1234567890abcdefgh");
    expect(deviceReturnTo("WDJB-MJHT")).toBe("/login/device?user_code=WDJB-MJHT");
    // Nothing in these values can leak into the query structure.
    expect(authorizeStatusURL("a&b=c#d")).toBe("/api/oauth/authorize?request_id=a%26b%3Dc%23d");
    expect(deviceStatusURL("a&b=c#d")).toBe("/api/oauth/device?user_code=a%26b%3Dc%23d");
    expect(authorizeReturnTo("a&b=c#d")).toBe("/login/authorize?request_id=a%26b%3Dc%23d");
    expect(deviceReturnTo("a&b=c#d")).toBe("/login/device?user_code=a%26b%3Dc%23d");
  });

  it("adds return_to to a Hub start path", () => {
    expect(buildProviderStartURL("/api/login/as/github/start", "/login/authorize?request_id=abc")).toBe(
      "/api/login/as/github/start?return_to=%2Flogin%2Fauthorize%3Frequest_id%3Dabc",
    );
    expect(buildProviderStartURL("/api/login/as/visitor", "/login/device?user_code=WDJB-MJHT")).toBe(
      "/api/login/as/visitor?return_to=%2Flogin%2Fdevice%3Fuser_code%3DWDJB-MJHT",
    );
  });

  it("keeps the other start parameters and replaces an existing return_to", () => {
    expect(buildProviderStartURL("/api/login/as/github/start?foo=bar", "/login/authorize?request_id=abc")).toBe(
      "/api/login/as/github/start?foo=bar&return_to=%2Flogin%2Fauthorize%3Frequest_id%3Dabc",
    );
    expect(buildProviderStartURL("/api/login/as/github/start?return_to=%2F", "/login/device?user_code=WDJB-MJHT")).toBe(
      "/api/login/as/github/start?return_to=%2Flogin%2Fdevice%3Fuser_code%3DWDJB-MJHT",
    );
  });

  it.each([
    "",
    "api/login/as/github/start",
    "https://evil.example/api/login/as/github/start",
    "//evil.example/api/login/as/github/start",
    "/\\evil.example/api/login/as/github/start",
    "javascript:alert(1)",
    "http:/api/login/as/github/start",
  ])("refuses a start URL that is not a Hub path: %j", (startURL) => {
    expect(buildProviderStartURL(startURL, "/login/authorize?request_id=abc")).toBeNull();
  });

  it.each(["https://evil.example/", "//evil.example/", "/\\evil.example/", "login/authorize", ""])(
    "refuses a return target that is not a Hub path: %j",
    (returnTo) => {
      expect(buildProviderStartURL("/api/login/as/github/start", returnTo)).toBeNull();
    },
  );
});
describe("validateLoopbackRedirectURI", () => {
  it("accepts the loopback callback of a CLI with an explicit port", () => {
    expect(validateLoopbackRedirectURI("http://127.0.0.1:48123/callback?code=abc&state=xyz")).toBe(
      "http://127.0.0.1:48123/callback?code=abc&state=xyz",
    );
    expect(validateLoopbackRedirectURI("http://[::1]:48123/callback?code=abc&state=xyz")).toBe(
      "http://[::1]:48123/callback?code=abc&state=xyz",
    );
    expect(validateLoopbackRedirectURI("http://127.0.0.1:1/callback")).toBe("http://127.0.0.1:1/callback");
    expect(validateLoopbackRedirectURI("http://127.0.0.1:65535/callback")).toBe("http://127.0.0.1:65535/callback");
  });

  it("accepts the deny callback with its error parameters", () => {
    expect(
      validateLoopbackRedirectURI("http://127.0.0.1:48123/callback?error=access_denied&error_description=The+user+denied&state=xyz"),
    ).toBe("http://127.0.0.1:48123/callback?error=access_denied&error_description=The+user+denied&state=xyz");
  });

  it("returns the normalized URL", () => {
    expect(validateLoopbackRedirectURI("HTTP://127.0.0.1:8080/callback?code=a%20b")).toBe("http://127.0.0.1:8080/callback?code=a%20b");
    expect(validateLoopbackRedirectURI("http://127.0.0.1:80/callback?code=abc")).toBe("http://127.0.0.1/callback?code=abc");
  });

  it.each([
    "https://127.0.0.1:48123/callback",
    "http://localhost:48123/callback",
    "http://localhost.:48123/callback",
    "http://127.0.0.1.nip.io:48123/callback",
    "http://127.0.0.2:48123/callback",
    "http://0.0.0.0:48123/callback",
    "http://[::ffff:127.0.0.1]:48123/callback",
    "http://[0:0:0:0:0:0:0:1]:48123/callback",
    // Numeric spellings of 127.0.0.1 that a URL parser would resolve to the loopback address.
    "http://2130706433:48123/callback",
    "http://0x7f.0.0.1:48123/callback",
    "http://0177.0.0.1:48123/callback",
  ])("refuses a host that is not the 127.0.0.1 or [::1] literal: %s", (value) => {
    expect(validateLoopbackRedirectURI(value)).toBeNull();
  });

  it.each([
    "http://user@127.0.0.1:48123/callback",
    "http://user:pass@127.0.0.1:48123/callback",
    "http://@127.0.0.1:48123/callback",
    "http://127.0.0.1:48123/callback#fragment",
    "http://127.0.0.1:48123/callback#",
    "http://127.0.0.1:48123/callback?code=abc#",
  ])("refuses userinfo or a fragment: %s", (value) => {
    expect(validateLoopbackRedirectURI(value)).toBeNull();
  });

  it.each([
    "http://127.0.0.1:48123",
    "http://127.0.0.1:48123?code=abc",
    "http://127.0.0.1:48123/",
    "http://127.0.0.1:48123/callback/",
    "http://127.0.0.1:48123/Callback",
    "http://127.0.0.1:48123/callbacks",
    "http://127.0.0.1:48123//callback",
    "http://127.0.0.1:48123/x/../callback",
    "http://127.0.0.1:48123/callback/../callback",
    "http://127.0.0.1:48123/%63allback",
    "http://127.0.0.1:48123/callback%2f",
    "http://127.0.0.1:48123/callback\\x",
  ])("refuses any path but /callback: %s", (value) => {
    expect(validateLoopbackRedirectURI(value)).toBeNull();
  });

  it.each([
    "http://127.0.0.1/callback",
    "http://[::1]/callback",
    "http://127.0.0.1:/callback",
    "http://127.0.0.1:0/callback",
    "http://127.0.0.1:00000/callback",
    "http://127.0.0.1:65536/callback",
    "http://127.0.0.1:99999/callback",
    "http://127.0.0.1:123456/callback",
    "http://127.0.0.1:abc/callback",
    "http://127.0.0.1:80x/callback",
    "http://127.0.0.1:-1/callback",
    "http://[::1]:0/callback",
  ])("refuses a missing or invalid port: %s", (value) => {
    expect(validateLoopbackRedirectURI(value)).toBeNull();
  });

  it.each([
    " http://127.0.0.1:48123/callback",
    "http://127.0.0.1:48123/callback ",
    "http://127.0.0.1:48123/call back",
    "http://127.0.0.1:48123/callback?code=a b",
    "http://127.0.0.1\n:48123/callback",
    "http://127.0.0.1:48123/callback?code=a\nb",
    `http://127.0.0.1:48123/callback?code=a${NUL}b`,
    "//127.0.0.1:48123/callback",
    "/callback",
    "127.0.0.1:48123/callback",
    "javascript:alert(1)",
    "http://127.0.0.1:48123/callback\nhttps://evil.example/",
  ])("refuses input that is not one clean http URL: %j", (value) => {
    expect(validateLoopbackRedirectURI(value)).toBeNull();
  });

  it.each([undefined, null, 42, {}, [], ""])("refuses a value that is not a URL string: %j", (value) => {
    expect(validateLoopbackRedirectURI(value)).toBeNull();
  });

  it("refuses an oversized URL", () => {
    const value = `http://127.0.0.1:48123/callback?code=${"a".repeat(REDIRECT_URI_MAX_LENGTH)}`;
    expect(validateLoopbackRedirectURI(value)).toBeNull();
  });
});

describe("parseCLIAuthRequest", () => {
  it.each(["login_required", "approval_required", "completed", "denied", "expired"])("maps the %s status", (status) => {
    expect(parseCLIAuthRequest({ status, client_id: "cloudping-cli", scope: "cloudping", request_id: "abc" })).toEqual({
      status,
      client_id: "cloudping-cli",
      scope: "cloudping",
    });
  });

  it("keeps a client or scope the page does not know", () => {
    expect(parseCLIAuthRequest({ status: "approval_required", client_id: "other-cli", scope: "cloudping extra" })).toEqual({
      status: "approval_required",
      client_id: "other-cli",
      scope: "cloudping extra",
    });
  });

  it("treats a missing or unusable client and scope as empty", () => {
    expect(parseCLIAuthRequest({ status: "expired" })).toEqual({ status: "expired", client_id: "", scope: "" });
    expect(parseCLIAuthRequest({ status: "expired", client_id: 7, scope: ["cloudping"] })).toEqual({
      status: "expired",
      client_id: "",
      scope: "",
    });
  });

  it.each([
    null,
    undefined,
    [],
    "login_required",
    3,
    {},
    { status: null },
    { status: 1 },
    { status: "" },
    { status: "pending" },
    { status: "LOGIN_REQUIRED" },
  ])("rejects a body that is not a known status: %j", (body) => {
    expect(() => parseCLIAuthRequest(body)).toThrow(CLIAuthError);
    expect(() => parseCLIAuthRequest(body)).toThrow(/Malformed/);
  });
});

describe("parseAuthorizeDecision", () => {
  it("maps the redirect target", () => {
    expect(parseAuthorizeDecision({ redirect_uri: "http://127.0.0.1:48123/callback?code=abc" })).toEqual({
      redirect_uri: "http://127.0.0.1:48123/callback?code=abc",
    });
  });

  it.each([null, undefined, [], "ok", 3, {}, { redirect_uri: "" }, { redirect_uri: 7 }, { redirect_uri: null }, { code: "abc" }])(
    "rejects a body without a redirect target: %j",
    (body) => {
      expect(() => parseAuthorizeDecision(body)).toThrow(/Malformed/);
    },
  );
});
describe("fetchAuthorizeStatus", () => {
  it("reads the Hub endpoint without caching and maps the state", async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      jsonResponse({ status: "approval_required", request_id: "req-1", client_id: "cloudping-cli", scope: "cloudping" }),
    );
    vi.stubGlobal("fetch", fetchMock);
    expect(await fetchAuthorizeStatus(" req-1 ")).toEqual({ status: "approval_required", client_id: "cloudping-cli", scope: "cloudping" });
    expect(fetchMock).toHaveBeenCalledWith("/api/oauth/authorize?request_id=req-1", {
      method: "GET",
      cache: "no-store",
      credentials: "same-origin",
      headers: { Accept: "application/json" },
      body: undefined,
      signal: undefined,
    });
  });

  it("forwards the abort signal of the query", async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ status: "login_required", client_id: "cloudping-cli", scope: "cloudping" }));
    vi.stubGlobal("fetch", fetchMock);
    const controller = new AbortController();
    await fetchAuthorizeStatus("req-1", controller.signal);
    expect(fetchMock).toHaveBeenCalledWith(expect.any(String), expect.objectContaining({ signal: controller.signal }));
  });

  it.each<[number, CLIAuthErrorKind]>([
    [400, "invalid"],
    [404, "invalid"],
    [409, "stale"],
    [410, "stale"],
    [401, "unauthorized"],
    [403, "unauthorized"],
    [408, "server"],
    [429, "server"],
    [500, "server"],
    [503, "server"],
  ])("classifies HTTP %i as %s", async (status, kind) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("", { status })));
    const error = await failureOf(fetchAuthorizeStatus("req-1"));
    expect(error).toBeInstanceOf(CLIAuthError);
    expect(error.kind).toBe(kind);
    expect(error.message).toBe(`Failed to load the authorization request: HTTP ${status}`);
  });

  it("treats a network error as a load failure", async () => {
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new TypeError("Failed to fetch")));
    expect(await kindOf(fetchAuthorizeStatus("req-1"))).toBe("network");
  });

  it("lets a cancelled request stay cancelled", async () => {
    const aborted = new DOMException("The operation was aborted.", "AbortError");
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(aborted));
    await expect(fetchAuthorizeStatus("req-1")).rejects.toBe(aborted);
  });

  it.each([
    ["<html>gateway</html>", 200],
    ["", 200],
    ["{}", 200],
    ['{"status":"unknown"}', 200],
  ])("treats an unusable body as a malformed response: %j", async (body, status) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(body, { status })));
    expect(await kindOf(fetchAuthorizeStatus("req-1"))).toBe("malformed");
  });

  it("rejects an unusable request id without calling the Hub", async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    expect(await kindOf(fetchAuthorizeStatus("bad id"))).toBe("invalid");
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("never repeats the request id in an error", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("", { status: 500 })));
    expect((await failureOf(fetchAuthorizeStatus("secret-request-id"))).message).not.toContain("secret-request-id");
  });
});

describe("fetchDeviceStatus", () => {
  it("reads the Hub endpoint with the upper-cased code and maps the state", async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ status: "login_required", client_id: "cloudping-cli", scope: "cloudping" }));
    vi.stubGlobal("fetch", fetchMock);
    expect(await fetchDeviceStatus(" wdjb-mjht ")).toEqual({ status: "login_required", client_id: "cloudping-cli", scope: "cloudping" });
    expect(fetchMock).toHaveBeenCalledWith(
      "/api/oauth/device?user_code=WDJB-MJHT",
      expect.objectContaining({ method: "GET", cache: "no-store", credentials: "same-origin", headers: { Accept: "application/json" } }),
    );
  });

  it("maps a device status the authorize endpoint does not report", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(jsonResponse({ status: "denied", client_id: "cloudping-cli", scope: "cloudping" })));
    expect(await fetchDeviceStatus("WDJB-MJHT")).toEqual({ status: "denied", client_id: "cloudping-cli", scope: "cloudping" });
  });

  it.each<[number, CLIAuthErrorKind]>([
    [400, "invalid"],
    [404, "invalid"],
    [409, "stale"],
    [401, "unauthorized"],
    [500, "server"],
  ])("classifies HTTP %i as %s", async (status, kind) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("", { status })));
    expect(await kindOf(fetchDeviceStatus("WDJB-MJHT"))).toBe(kind);
  });

  it("treats a network error as a load failure", async () => {
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new TypeError("Failed to fetch")));
    expect(await kindOf(fetchDeviceStatus("WDJB-MJHT"))).toBe("network");
  });

  it("treats a body that is not JSON as a load failure", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("<html>gateway</html>", { status: 200 })));
    expect(await kindOf(fetchDeviceStatus("WDJB-MJHT"))).toBe("malformed");
  });

  it("rejects an unusable code without calling the Hub", async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    expect(await kindOf(fetchDeviceStatus("ab"))).toBe("invalid");
    expect(fetchMock).not.toHaveBeenCalled();
  });
});

describe("postAuthorizeDecision", () => {
  it.each(["approve", "deny"] as const)(
    "posts the %s decision as JSON with the session cookie and returns the redirect target",
    async (decision) => {
      const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ redirect_uri: "http://127.0.0.1:48123/callback?state=xyz" }));
      vi.stubGlobal("fetch", fetchMock);
      expect(await postAuthorizeDecision({ requestId: " req-1 ", decision })).toEqual({
        redirect_uri: "http://127.0.0.1:48123/callback?state=xyz",
      });
      expect(fetchMock).toHaveBeenCalledWith("/api/oauth/authorize/decision", {
        method: "POST",
        cache: "no-store",
        credentials: "same-origin",
        headers: { Accept: "application/json", "Content-Type": "application/json" },
        body: JSON.stringify({ request_id: "req-1", decision }),
        signal: undefined,
      });
    },
  );

  it.each<[number, CLIAuthErrorKind]>([
    [400, "invalid"],
    [404, "invalid"],
    [409, "stale"],
    [401, "unauthorized"],
    [500, "server"],
  ])("classifies HTTP %i as %s", async (status, kind) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("", { status })));
    expect(await kindOf(postAuthorizeDecision({ requestId: "req-1", decision: "approve" }))).toBe(kind);
  });

  it("treats a network error as a failure", async () => {
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new TypeError("Failed to fetch")));
    expect(await kindOf(postAuthorizeDecision({ requestId: "req-1", decision: "deny" }))).toBe("network");
  });

  it.each(["", "{}", '{"error":"invalid_request"}', "<html>gateway</html>"])(

    "treats a response without a redirect target as malformed: %j",

    async (body) => {

      vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(body, { status: 200 })));

      expect(await kindOf(postAuthorizeDecision({ requestId: "req-1", decision: "approve" }))).toBe("malformed");

    },

  );

  it("rejects an unusable request id without calling the Hub", async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    expect(await kindOf(postAuthorizeDecision({ requestId: "bad id", decision: "approve" }))).toBe("invalid");
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it("never repeats the request id or the redirect target in an error", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("", { status: 409 })));
    const error = await failureOf(postAuthorizeDecision({ requestId: "secret-request-id", decision: "approve" }));
    expect(error.message).not.toContain("secret-request-id");
    expect(error.message).not.toContain("callback");
  });
});

describe("postDeviceDecision", () => {
  it.each(["approve", "deny"] as const)("posts the %s decision as JSON with the session cookie", async (decision) => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ status: "completed" }));
    vi.stubGlobal("fetch", fetchMock);
    expect(await postDeviceDecision({ userCode: " wdjb-mjht ", decision })).toBeUndefined();
    expect(fetchMock).toHaveBeenCalledWith("/api/oauth/device/decision", {
      method: "POST",
      cache: "no-store",
      credentials: "same-origin",
      headers: { Accept: "application/json", "Content-Type": "application/json" },
      body: JSON.stringify({ user_code: "WDJB-MJHT", decision }),
      signal: undefined,
    });
  });

  it.each<[string | null, number]>([
    ["", 200],
    ["ok", 200],
    ["{}", 200],
    [null, 204],
  ])("accepts any successful body: %j", async (body, status) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response(body, { status })));
    await expect(postDeviceDecision({ userCode: "WDJB-MJHT", decision: "approve" })).resolves.toBeUndefined();
  });

  it.each<[number, CLIAuthErrorKind]>([
    [400, "invalid"],
    [404, "invalid"],
    [409, "stale"],
    [401, "unauthorized"],
    [500, "server"],
  ])("classifies HTTP %i as %s", async (status, kind) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("", { status })));
    expect(await kindOf(postDeviceDecision({ userCode: "WDJB-MJHT", decision: "deny" }))).toBe(kind);
  });

  it("treats a network error as a failure", async () => {
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new TypeError("Failed to fetch")));
    expect(await kindOf(postDeviceDecision({ userCode: "WDJB-MJHT", decision: "approve" }))).toBe("network");
  });

  it("rejects an unusable code without calling the Hub", async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal("fetch", fetchMock);
    expect(await kindOf(postDeviceDecision({ userCode: "ab", decision: "approve" }))).toBe("invalid");
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
describe("status hooks", () => {
  it("keys the authorize query by request id, without automatic retries", () => {
    useAuthorizeStatus("req-1");
    expect(useQuery).toHaveBeenCalledWith(expect.objectContaining({
      queryKey: cliAuthStatusQueryKey("authorize", "req-1"),
      queryFn: expect.any(Function),
      enabled: true,
      retry: false,
      refetchOnWindowFocus: true,
      networkMode: "always",
    }));
    expect(cliAuthStatusQueryKey("authorize", "req-1")).toEqual(["cli-auth", "authorize", "req-1"]);
  });

  it("stays disabled until the authorize page has a request id", () => {
    useAuthorizeStatus(null);
    expect(useQuery).toHaveBeenCalledWith(expect.objectContaining({
      queryKey: ["cli-auth", "authorize", ""],
      enabled: false,
    }));
  });

  it("loads the authorize state with the signal of the query", async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ status: "completed", client_id: "cloudping-cli", scope: "cloudping" }));
    vi.stubGlobal("fetch", fetchMock);
    useAuthorizeStatus("req-1");
    const controller = new AbortController();
    expect(await statusOptions().queryFn({ signal: controller.signal })).toEqual({
      status: "completed",
      client_id: "cloudping-cli",
      scope: "cloudping",
    });
    expect(fetchMock).toHaveBeenCalledWith("/api/oauth/authorize?request_id=req-1", expect.objectContaining({ signal: controller.signal }));
  });

  it("keys the device query by code and stays disabled until a code is submitted", () => {
    useDeviceStatus("WDJB-MJHT");
    expect(useQuery).toHaveBeenCalledWith(expect.objectContaining({
      queryKey: ["cli-auth", "device", "WDJB-MJHT"],
      enabled: true,
      retry: false,
      refetchOnWindowFocus: true,
      networkMode: "always",
    }));
    vi.mocked(useQuery).mockClear();
    useDeviceStatus(null);
    expect(useQuery).toHaveBeenCalledWith(expect.objectContaining({ queryKey: ["cli-auth", "device", ""], enabled: false }));
  });

  it("loads the device state with the signal of the query", async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ status: "approval_required", client_id: "cloudping-cli", scope: "cloudping" }));
    vi.stubGlobal("fetch", fetchMock);
    useDeviceStatus("WDJB-MJHT");
    expect(await statusOptions().queryFn({ signal: new AbortController().signal })).toEqual({
      status: "approval_required",
      client_id: "cloudping-cli",
      scope: "cloudping",
    });
    expect(fetchMock).toHaveBeenCalledWith("/api/oauth/device?user_code=WDJB-MJHT", expect.any(Object));
  });
});

describe("decision hooks", () => {
  it("submits an authorize decision exactly once per call", async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ redirect_uri: "http://127.0.0.1:1/callback" }));
    vi.stubGlobal("fetch", fetchMock);
    useAuthorizeDecision();
    expect(useMutation).toHaveBeenCalledWith(expect.objectContaining({ mutationFn: expect.any(Function), retry: false, networkMode: "always" }));
    const submit = mutationFn<AuthorizeDecisionInput, AuthorizeDecisionResult>(vi.mocked(useMutation));
    expect(await submit({ requestId: "req-1", decision: "deny" })).toEqual({ redirect_uri: "http://127.0.0.1:1/callback" });
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it("submits a device decision exactly once per call", async () => {
    const fetchMock = vi.fn().mockResolvedValue(new Response(null, { status: 204 }));
    vi.stubGlobal("fetch", fetchMock);
    useDeviceDecision();
    expect(useMutation).toHaveBeenCalledWith(expect.objectContaining({ mutationFn: expect.any(Function), retry: false, networkMode: "always" }));
    const submit = mutationFn<DeviceDecisionInput, void>(vi.mocked(useMutation));
    await expect(submit({ userCode: "WDJB-MJHT", decision: "approve" })).resolves.toBeUndefined();
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });
});

describe("describeCLIAuthError", () => {
  it.each<[CLIAuthErrorKind, string]>([
    ["network", "Could not reach the server. Check your connection and try again."],
    ["server", "The server could not complete the request. Try again in a moment."],
    ["malformed", "The server returned an unexpected response. Try again in a moment."],
    ["unauthorized", "Your sign-in session is no longer valid. Sign in again to continue."],
  ])("explains a %s failure the same way in both flows", (kind, message) => {
    const error = new CLIAuthError(kind, "detail");
    expect(describeCLIAuthError(error, "authorize")).toBe(message);
    expect(describeCLIAuthError(error, "device")).toBe(message);
  });

  it("tells an unknown request from an unknown code", () => {
    expect(describeCLIAuthError(new CLIAuthError("invalid", "detail"), "authorize")).toBe(
      "This authorization request was not found. Start the sign-in again from your terminal.",
    );
    expect(describeCLIAuthError(new CLIAuthError("invalid", "detail"), "device")).toBe(
      "This code was not recognized. Check the code from terminal and try again.",
    );
    expect(describeCLIAuthError(new CLIAuthError("stale", "detail"), "authorize")).toBe(
      "This request has already been answered or has expired.",
    );
    expect(describeCLIAuthError(new CLIAuthError("stale", "detail"), "device")).toBe(
      "This code has already been answered or has expired.",
    );
  });

  it("never repeats the transport detail of the failure", () => {
    const error = new CLIAuthError("server", "Failed to load the authorization request: HTTP 503 (request_id=secret-id)");
    expect(describeCLIAuthError(error, "authorize")).not.toContain("503");
    expect(describeCLIAuthError(error, "authorize")).not.toContain("secret-id");
  });

  it("treats an unexpected error as a network failure", () => {
    expect(toCLIAuthError(new TypeError("Failed to fetch")).kind).toBe("network");
    expect(toCLIAuthError("boom").kind).toBe("network");
    expect(describeCLIAuthError(new TypeError("Failed to fetch"), "device")).toBe(
      "Could not reach the server. Check your connection and try again.",
    );
    const error = new CLIAuthError("stale", "detail");
    expect(toCLIAuthError(error)).toBe(error);
  });
});

describe("cliClientLabel", () => {
  it("names the built-in CLI after the site", () => {
    expect(cliClientLabel("cloudping-cli", "CloudPing")).toBe("CloudPing CLI");
    expect(cliClientLabel("cloudping-cli", "Acme")).toBe("Acme CLI");
  });

  it("shows any other client id as it is and flags a missing one", () => {
    expect(cliClientLabel("other-cli", "CloudPing")).toBe("other-cli");
    expect(cliClientLabel("CloudPing-CLI", "CloudPing")).toBe("CloudPing-CLI");
    expect(cliClientLabel("", "CloudPing")).toBe("An unknown application");
  });
});
