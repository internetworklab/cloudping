import { QueryClient, QueryClientProvider, type UseQueryResult } from "@tanstack/react-query";
import { isValidElement, type ReactElement, type ReactNode } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi } from "vitest";
import { useSSOProviders, type SSOProvider } from "@/apis/sso-providers";
import LoginPage from "../page";

vi.mock("@/apis/sso-providers", async (importOriginal) => {
  const actual = await importOriginal<typeof import("@/apis/sso-providers")>();
  return { ...actual, useSSOProviders: vi.fn() };
});

const github: SSOProvider = {
  id: "github",
  type: "github",
  display_name: "GitHub",
  icon_data_url: "data:image/svg+xml;base64,PHN2Zy8+",
  start_url: "/api/login/as/github/start",
  sort_order: 0,
};
// A second instance of the same type: buttons are per id, never per type.
const githubEnterprise: SSOProvider = {
  ...github,
  id: "github-enterprise",
  display_name: "GitHub Enterprise",
  start_url: "/api/login/as/github-enterprise/start",
};
const visitor: SSOProvider = {
  id: "visitor",
  type: "visitor",
  display_name: "Visitor",
  icon_data_url: "data:image/svg+xml;base64,PHN2Zy8+",
  start_url: "/api/login/as/visitor",
  sort_order: 0,
};
const providers = [github, githubEnterprise, visitor];

type ProvidersQuery = UseQueryResult<SSOProvider[], Error>;

function mockQuery(overrides: Partial<ProvidersQuery>): ProvidersQuery {
  const result = {
    data: undefined,
    error: null,
    isPending: false,
    isFetching: false,
    isError: false,
    isSuccess: false,
    refetch: vi.fn(),
    ...overrides,
  };
  vi.mocked(useSSOProviders).mockReturnValue(result as unknown as ProvidersQuery);
  return result;
}

function render(): string {
  return renderToStaticMarkup(
    <QueryClientProvider client={new QueryClient()}>
      <LoginPage />
    </QueryClientProvider>,
  );
}

// This suite has no DOM, so the page is also called as a plain function with the data hook
// stubbed: the returned element tree still carries the button keys and click handlers.
function elementsOf(node: ReactNode, elements: ReactElement[] = []): ReactElement[] {
  if (Array.isArray(node)) {
    node.forEach((child) => elementsOf(child, elements));
    return elements;
  }
  if (!isValidElement(node)) return elements;
  elements.push(node);
  return elementsOf((node.props as { children?: ReactNode }).children, elements);
}

function withProps<T>(elements: ReactElement[], matches: (props: T) => boolean): T[] {
  return elements.map((element) => element.props as T).filter(matches);
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.mocked(useSSOProviders).mockReset();
});

describe("LoginPage states", () => {
  it("shows a progress indicator while the first list is loading", () => {
    mockQuery({ isPending: true, isFetching: true });
    const markup = render();
    expect(markup).toContain("MuiCircularProgress");
    expect(markup).toContain("Loading sign-in options");
    expect(markup).not.toContain("Retry");
    expect(markup).not.toContain("No sign-in methods");
  });

  it("shows an error with Retry when the first load fails", () => {
    mockQuery({ isError: true, error: new Error("Failed to load sign-in providers: HTTP 503") });
    const markup = render();
    expect(markup).toContain("MuiAlert-colorError");
    expect(markup).toContain("Could not load the sign-in options");
    expect(markup).toContain("Retry");
    expect(markup).not.toContain("MuiCircularProgress");
    // The transport detail stays out of the page.
    expect(markup).not.toContain("HTTP 503");
  });

  it("asks the query to refetch from the failure state", () => {
    const query = mockQuery({ isError: true, error: new Error("HTTP 503"), isFetching: true });
    const [failure] = withProps<{ onRetry?: () => void; retrying?: boolean }>(
      elementsOf(LoginPage()),
      (props) => typeof props.onRetry === "function",
    );
    expect(failure.retrying).toBe(true);
    failure.onRetry?.();
    expect(query.refetch).toHaveBeenCalledTimes(1);
  });

  it("shows the empty message when the server enables no sign-in method", () => {
    mockQuery({ data: [], isSuccess: true });
    const markup = render();
    expect(markup).toContain("No sign-in methods are enabled on this server.");
    expect(markup).not.toContain("<button");
    expect(markup).not.toContain("MuiCircularProgress");
  });

  it("renders one button per provider with its decorative 20x20 icon", () => {
    mockQuery({ data: providers, isSuccess: true });
    const markup = render();
    expect(markup.match(/<button[\s>]/g)).toHaveLength(3);
    expect(markup).toContain("Continue with GitHub");
    expect(markup).toContain("Continue with GitHub Enterprise");
    expect(markup).toContain("Continue as a visitor");
    const images = markup.match(/<img[^>]*>/g) ?? [];
    expect(images).toHaveLength(3);
    images.forEach((image, index) => {
      expect(image).toContain(`src="${providers[index].icon_data_url}"`);
      expect(image).toMatch(/ alt=""/);
      expect(image).toMatch(/ width="20"/);
      expect(image).toMatch(/ height="20"/);
    });
  });

  it("keeps the loaded list when a background refresh fails", () => {
    mockQuery({ data: providers, isError: true, isFetching: true, error: new Error("HTTP 503") });
    const markup = render();
    expect(markup).toContain("Continue with GitHub");
    expect(markup).toContain("Continue as a visitor");
    expect(markup).not.toContain("Retry");
    expect(markup).not.toContain("MuiAlert");
    expect(markup).not.toContain("MuiCircularProgress");
  });

  it("falls back to a generic glyph when the Hub sends no usable icon", () => {
    mockQuery({ data: [{ ...github, icon_data_url: "" }], isSuccess: true });
    const markup = render();
    expect(markup).not.toContain("<img");
    expect(markup).toContain("MuiSvgIcon-root");
  });
});

describe("LoginPage provider buttons", () => {
  it("keys every button by its provider id and starts that provider on the Hub", () => {
    mockQuery({ data: providers, isSuccess: true });
    const assign = vi.fn();
    vi.stubGlobal("window", { location: { assign } });
    const buttons = elementsOf(LoginPage()).flatMap((element) => {
      const props = element.props as { children?: unknown; onClick?: unknown };
      return typeof props.onClick === "function" && typeof props.children === "string"
        ? [{ key: String(element.key ?? "").replace(/^\.\$/, ""), label: props.children, onClick: props.onClick as () => void }]
        : [];
    });
    expect(buttons.map(({ key, label }) => [key, label])).toEqual([
      ["github", "Continue with GitHub"],
      ["github-enterprise", "Continue with GitHub Enterprise"],
      ["visitor", "Continue as a visitor"],
    ]);
    buttons.forEach((button) => button.onClick());
    expect(assign.mock.calls).toEqual([
      ["/api/login/as/github/start"],
      ["/api/login/as/github-enterprise/start"],
      ["/api/login/as/visitor"],
    ]);
  });
});
