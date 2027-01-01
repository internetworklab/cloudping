import { useQuery } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  fetchSSOProviders,
  parseSSOProviders,
  providerLoginLabel,
  ssoProvidersQueryKey,
  useSSOProviders,
  type SSOProvider,
} from "../sso-providers";

// The hook only needs React to run, so useQuery is the single stub in this file.
vi.mock("@tanstack/react-query", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@tanstack/react-query")>();
  return { ...actual, useQuery: vi.fn(() => ({})) };
});

const github: SSOProvider = {
  id: "github",
  type: "github",
  display_name: "GitHub",
  icon_data_url: "data:image/svg+xml;base64,PHN2Zy8+",
  start_url: "/api/login/as/github/start",
};
const visitor: SSOProvider = {
  id: "visitor",
  type: "visitor",
  display_name: "Visitor",
  icon_data_url: "data:image/svg+xml;base64,PHN2Zy8+",
  start_url: "/api/login/as/visitor",
};

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.mocked(useQuery).mockClear();
});

describe("fetchSSOProviders", () => {
  it("reads the Hub endpoint without caching and maps the providers", async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ providers: [github, visitor] }));
    vi.stubGlobal("fetch", fetchMock);
    expect(await fetchSSOProviders()).toEqual([github, visitor]);
    expect(fetchMock).toHaveBeenCalledWith("/api/login/providers", expect.objectContaining({ cache: "no-store" }));
  });

  it("forwards the abort signal of the query", async () => {
    const fetchMock = vi.fn().mockResolvedValue(jsonResponse({ providers: [] }));
    vi.stubGlobal("fetch", fetchMock);
    const controller = new AbortController();
    await fetchSSOProviders(controller.signal);
    expect(fetchMock).toHaveBeenCalledWith("/api/login/providers", expect.objectContaining({ signal: controller.signal }));
  });

  it.each([404, 429, 500, 503])("treats HTTP %i as a load failure", async (status) => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("", { status })));
    await expect(fetchSSOProviders()).rejects.toThrow(`HTTP ${status}`);
  });

  it("treats a network error as a load failure", async () => {
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new TypeError("Failed to fetch")));
    await expect(fetchSSOProviders()).rejects.toThrow("Failed to fetch");
  });

  it("treats a body that is not JSON as a load failure", async () => {
    vi.stubGlobal("fetch", vi.fn().mockResolvedValue(new Response("<html>gateway</html>", { status: 200 })));
    await expect(fetchSSOProviders()).rejects.toThrow();
  });
});

describe("parseSSOProviders", () => {
  it("returns an empty list when no provider is enabled", () => {
    expect(parseSSOProviders({ providers: [] })).toEqual([]);
  });

  it("maps the wire fields and keeps the Hub order", () => {
    const okta = { id: "okta", type: "generic_oidc", display_name: "Okta", icon_data_url: "", start_url: "/api/login/as/okta/start" };
    expect(parseSSOProviders({ providers: [visitor, okta, github] })).toEqual([visitor, okta, github]);
  });

  it("keeps a provider type the page does not know yet", () => {
    const future = { id: "future", type: "passkey", display_name: "Passkey", icon_data_url: "", start_url: "/api/login/as/future/start" };
    expect(parseSSOProviders({ providers: [future] })).toEqual([future]);
  });

  it("drops entries that cannot be rendered or started safely", () => {
    const valid = { id: "github", type: "github", display_name: "GitHub", icon_data_url: "", start_url: "/api/login/as/github/start" };
    const dropped = [
      null,
      "github",
      {},
      { ...valid, id: "" },
      { ...valid, id: 7 },
      { ...valid, id: "no-name", display_name: "" },
      { ...valid, id: "no-type", type: undefined },
      { ...valid, id: "no-start", start_url: undefined },
      { ...valid, id: "relative", start_url: "api/login/as/relative/start" },
      { ...valid, id: "absolute", start_url: "https://evil.example/api/login/as/absolute/start" },
      { ...valid, id: "protocol-relative", start_url: "//evil.example/api/login/as/x/start" },
      { ...valid, id: "backslash", start_url: "/\\evil.example/api/login/as/x/start" },
      { ...valid, id: "script", start_url: "javascript:alert(1)" },
    ];
    expect(parseSSOProviders({ providers: [...dropped, valid] })).toEqual([valid]);
  });

  it("clears an icon that is not an image data URL", () => {
    const providers = [
      { ...github, id: "remote", icon_data_url: "https://cdn.example/logo.png" },
      { ...github, id: "script", icon_data_url: "javascript:alert(1)" },
      { ...github, id: "markup", icon_data_url: "data:text/html;base64,PHN2Zz4=" },
      { ...github, id: "missing", icon_data_url: undefined },
    ];
    expect(parseSSOProviders({ providers }).map((provider) => provider.icon_data_url)).toEqual(["", "", "", ""]);
    expect(parseSSOProviders({ providers: [{ ...github, icon_data_url: "DATA:IMAGE/PNG;base64,AA==" }] })[0].icon_data_url)
      .toBe("DATA:IMAGE/PNG;base64,AA==");
  });

  it("keeps the first entry of a repeated id", () => {
    const second = { ...github, display_name: "GitHub again", start_url: "/api/login/as/github-again/start" };
    expect(parseSSOProviders({ providers: [github, second] })).toEqual([github]);
  });

  it.each([null, [], "providers", 3, {}, { providers: null }, { providers: {} }, { items: [] }])(
    "rejects a body that is not a providers list: %j",
    (body) => {
      expect(() => parseSSOProviders(body)).toThrow(/Malformed/);
    },
  );
});

describe("providerLoginLabel", () => {
  it("names the provider", () => {
    expect(providerLoginLabel(github)).toBe("Continue with GitHub");
    expect(providerLoginLabel({ ...github, id: "acme", type: "generic_oidc", display_name: "Acme SSO" })).toBe("Continue with Acme SSO");
  });

  it("uses the fixed wording for the visitor type whatever its id and name", () => {
    expect(providerLoginLabel(visitor)).toBe("Continue as a visitor");
    expect(providerLoginLabel({ ...visitor, id: "guest", display_name: "Guest" })).toBe("Continue as a visitor");
    expect(providerLoginLabel({ ...github, id: "visitor", display_name: "Visitor" })).toBe("Continue with Visitor");
  });
});

describe("useSSOProviders", () => {
  it("polls every 15 seconds, re-checks on focus and keeps the last good list", () => {
    useSSOProviders();
    expect(useQuery).toHaveBeenCalledWith(expect.objectContaining({
      queryKey: ssoProvidersQueryKey,
      queryFn: expect.any(Function),
      refetchInterval: 15_000,
      refetchOnWindowFocus: true,
      placeholderData: expect.any(Function),
      retry: false,
    }));
  });
});
