import type { UseQueryResult } from "@tanstack/react-query";
import { isValidElement, type ReactElement, type ReactNode } from "react";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, describe, expect, it, vi, type Mock } from "vitest";
import { useSSOProviders, type SSOProvider } from "@/apis/sso-providers";
import { ApprovalPanel, DecisionButtons, GrantSummary } from "../ApprovalPanel";
import { AuthCard, AuthError, AuthLoading, AuthNotice } from "../AuthCard";
import { DeviceCodeForm } from "../DeviceCodeForm";
import { ProviderOptions } from "../ProviderOptions";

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
const visitor: SSOProvider = {
  id: "visitor",
  type: "visitor",
  display_name: "Visitor",
  icon_data_url: "",
  start_url: "/api/login/as/visitor",
  sort_order: 0,
};
const returnTo = "/login/authorize?request_id=req-1";
const approval = { status: "approval_required", client_id: "cloudping-cli", scope: "cloudping" } as const;

type ProvidersQuery = UseQueryResult<SSOProvider[], Error>;

function mockQuery(overrides: Partial<ProvidersQuery>): ProvidersQuery & { refetch: Mock } {
  const refetch = vi.fn();
  const result = {
    data: undefined,
    error: null,
    isPending: false,
    isFetching: false,
    isError: false,
    isSuccess: false,
    refetch,
    ...overrides,
  };
  vi.mocked(useSSOProviders).mockReturnValue(result as unknown as ProvidersQuery);
  return result as unknown as ProvidersQuery & { refetch: Mock };
}

// The components without hooks are also called as plain functions: the returned element tree
// still carries the click and submit handlers a DOM would have received.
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

function buttonsOf(node: ReactNode): { key: string; label: string; onClick: () => void }[] {
  return elementsOf(node).flatMap((element) => {
    const props = element.props as { children?: unknown; onClick?: unknown };
    return typeof props.onClick === "function" && typeof props.children === "string"
      ? [{ key: String(element.key ?? "").replace(/^\.\$/, ""), label: props.children, onClick: props.onClick as () => void }]
      : [];
  });
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.mocked(useSSOProviders).mockReset();
});

describe("AuthCard", () => {
  it("is one main landmark with one heading and the description", () => {
    const markup = renderToStaticMarkup(
      <AuthCard title="Authorize CloudPing CLI" description="Read this first.">
        <p>body</p>
      </AuthCard>,
    );
    expect(markup).toContain("<main");
    expect(markup.match(/<h1[\s>]/g)).toHaveLength(1);
    expect(markup).toContain("Authorize CloudPing CLI");
    expect(markup).toContain("Read this first.");
    expect(markup).toContain("<p>body</p>");
  });

  it("leaves the description out when there is none", () => {
    const markup = renderToStaticMarkup(<AuthCard title="Enter the code from terminal">{null}</AuthCard>);
    expect(markup).toContain("Enter the code from terminal");
    expect(markup).not.toContain("MuiTypography-body2");
  });
});

describe("AuthLoading", () => {
  it("announces the label next to the progress indicator", () => {
    const markup = renderToStaticMarkup(<AuthLoading label="Checking the code…" />);
    expect(markup).toContain('role="status"');
    expect(markup).toContain("MuiCircularProgress");
    expect(markup).toContain("Checking the code…");
  });
});

describe("AuthError", () => {
  it("shows the message in an alert with a Retry button", () => {
    const onRetry = vi.fn();
    const markup = renderToStaticMarkup(<AuthError message="Could not reach the server." onRetry={onRetry} />);
    expect(markup).toContain('role="alert"');
    expect(markup).toContain("MuiAlert-colorError");
    expect(markup).toContain("Could not reach the server.");
    expect(markup).toContain("Retry");
    expect(markup).not.toMatch(/<button[^>]*\sdisabled/);
    buttonsOf(AuthError({ message: "Could not reach the server.", onRetry }))[0].onClick();
    expect(onRetry).toHaveBeenCalledTimes(1);
  });

  it("disables the button while retrying and can rename it", () => {
    const markup = renderToStaticMarkup(
      <AuthError message="Nothing was opened." onRetry={() => {}} retrying retryLabel="Check again" />,
    );
    expect(markup).toContain("Check again");
    expect(markup).not.toContain(">Retry<");
    expect(markup).toMatch(/<button[^>]*disabled/);
  });

  it("offers no button when retrying cannot help", () => {
    const markup = renderToStaticMarkup(<AuthError message="Nothing was opened." />);
    expect(markup).not.toContain("<button");
  });
});

describe("AuthNotice", () => {
  it("shows a titled alert of the given severity", () => {
    const markup = renderToStaticMarkup(
      <AuthNotice severity="success" title="The CLI is authorized">
        Return to your terminal.
      </AuthNotice>,
    );
    expect(markup).toContain("MuiAlert-colorSuccess");
    expect(markup).toContain("MuiAlertTitle");
    expect(markup).toContain("The CLI is authorized");
    expect(markup).toContain("Return to your terminal.");
  });

  it("is informational unless told otherwise", () => {
    expect(renderToStaticMarkup(<AuthNotice title="Request denied">Nothing happened.</AuthNotice>)).toContain("MuiAlert-colorInfo");
  });
});

describe("ProviderOptions", () => {
  it("shows a progress indicator while the first list is loading", () => {
    mockQuery({ isPending: true, isFetching: true });
    const markup = renderToStaticMarkup(<ProviderOptions returnTo={returnTo} />);
    expect(markup).toContain('role="status"');
    expect(markup).toContain("Loading sign-in options");
    expect(markup).not.toContain("Retry");
  });

  it("shows an error with Retry when the first load fails", () => {
    const query = mockQuery({ isError: true, error: new Error("HTTP 503"), isFetching: true });
    const markup = renderToStaticMarkup(<ProviderOptions returnTo={returnTo} />);
    expect(markup).toContain("MuiAlert-colorError");
    expect(markup).toContain("Could not load the sign-in options");
    expect(markup).not.toContain("HTTP 503");
    expect(markup).toMatch(/<button[^>]*disabled/);
    buttonsOf(ProviderOptions({ returnTo }))[0].onClick();
    expect(query.refetch).toHaveBeenCalledTimes(1);
  });

  it("shows the empty message when the server enables no sign-in method", () => {
    mockQuery({ data: [], isSuccess: true });
    const markup = renderToStaticMarkup(<ProviderOptions returnTo={returnTo} />);
    expect(markup).toContain("No sign-in methods are enabled on this server.");
    expect(markup).not.toContain("<button");
  });

  it("renders one button per provider with its decorative 20x20 icon", () => {
    mockQuery({ data: [github, visitor], isSuccess: true });
    const markup = renderToStaticMarkup(<ProviderOptions returnTo={returnTo} />);
    expect(markup.match(/<button[\s>]/g)).toHaveLength(2);
    expect(markup).toContain("Continue with GitHub");
    expect(markup).toContain("Continue as a visitor");
    const images = markup.match(/<img[^>]*>/g) ?? [];
    expect(images).toHaveLength(1);
    expect(images[0]).toContain(`src="${github.icon_data_url}"`);
    expect(images[0]).toMatch(/ alt=""/);
    expect(images[0]).toMatch(/ width="20"/);
    expect(images[0]).toMatch(/ height="20"/);
  });

  it("keeps the loaded list when a background refresh fails", () => {
    mockQuery({ data: [github], isError: true, isFetching: true, error: new Error("HTTP 503") });
    const markup = renderToStaticMarkup(<ProviderOptions returnTo={returnTo} />);
    expect(markup).toContain("Continue with GitHub");
    expect(markup).not.toContain("Retry");
    expect(markup).not.toContain("MuiAlert");
  });

  it("starts every provider on the Hub with the return target", () => {
    mockQuery({ data: [github, visitor], isSuccess: true });
    const assign = vi.fn();
    vi.stubGlobal("window", { location: { assign } });
    const buttons = buttonsOf(ProviderOptions({ returnTo }));
    expect(buttons.map(({ key, label }) => [key, label])).toEqual([
      ["github", "Continue with GitHub"],
      ["visitor", "Continue as a visitor"],
    ]);
    buttons.forEach((button) => button.onClick());
    expect(assign.mock.calls).toEqual([
      ["/api/login/as/github/start?return_to=%2Flogin%2Fauthorize%3Frequest_id%3Dreq-1"],
      ["/api/login/as/visitor?return_to=%2Flogin%2Fauthorize%3Frequest_id%3Dreq-1"],
    ]);
  });

  it("cannot start a provider whose start URL is not a Hub path", () => {
    const offsite = { ...github, id: "offsite", start_url: "https://evil.example/api/login/as/offsite/start" };
    mockQuery({ data: [offsite], isSuccess: true });
    const assign = vi.fn();
    vi.stubGlobal("window", { location: { assign } });
    const markup = renderToStaticMarkup(<ProviderOptions returnTo={returnTo} />);
    expect(markup).toContain("Continue with GitHub");
    expect(markup).toMatch(/<button[^>]*disabled/);
    buttonsOf(ProviderOptions({ returnTo }))[0].onClick();
    expect(assign).not.toHaveBeenCalled();
  });
});

describe("GrantSummary", () => {
  it("lists the client and the scope in a description list", () => {
    const markup = renderToStaticMarkup(<GrantSummary clientId="cloudping-cli" scope="cloudping" />);
    expect(markup).toContain("<dl");
    expect(markup.match(/<dt[\s>]/g)).toHaveLength(2);
    expect(markup.match(/<dd[\s>]/g)).toHaveLength(2);
    expect(markup).toContain("Client ID");
    expect(markup).toContain("cloudping-cli");
    expect(markup).toContain("Scope");
    expect(markup).toContain("cloudping");
    expect(markup).not.toContain("Code from terminal");
    // The CLI's polling secret is never called a device code on this page.
    expect(markup).not.toMatch(/device code/i);
  });

  it("shows the user code from the terminal when one is being approved", () => {
    const markup = renderToStaticMarkup(<GrantSummary clientId="cloudping-cli" scope="cloudping" code="WDJB-MJHT" />);
    expect(markup.match(/<dt[\s>]/g)).toHaveLength(3);
    expect(markup).toContain("Code from terminal");
    expect(markup).toContain("WDJB-MJHT");
    expect(markup).not.toMatch(/device code/i);
  });

  it("says so when the Hub reported no client or scope", () => {
    const markup = renderToStaticMarkup(<GrantSummary clientId="" scope="" />);
    expect(markup.match(/<dd[^>]*>not specified<\/dd>/g)).toHaveLength(2);
  });
});

describe("DecisionButtons", () => {
  it("offers Allow and Deny, and reports the choice", () => {
    const onDecide = vi.fn();
    const markup = renderToStaticMarkup(<DecisionButtons pending={null} onDecide={onDecide} />);
    expect(markup.match(/<button[\s>]/g)).toHaveLength(2);
    expect(markup).toContain("Allow");
    expect(markup).toContain("Deny");
    expect(markup.match(/aria-disabled="false"/g)).toHaveLength(2);
    expect(markup).not.toContain('aria-disabled="true"');
    expect(markup).not.toContain("MuiCircularProgress");
    const buttons = buttonsOf(DecisionButtons({ pending: null, onDecide }));
    expect(buttons.map(({ label }) => label)).toEqual(["Allow", "Deny"]);
    buttons.forEach((button) => button.onClick());
    expect(onDecide.mock.calls).toEqual([["approve"], ["deny"]]);
  });

  it.each(["approve", "deny"] as const)("marks both buttons unavailable while %s is in flight", (pending) => {
    const markup = renderToStaticMarkup(<DecisionButtons pending={pending} onDecide={() => {}} />);
    expect(markup.match(/aria-disabled="true"/g)).toHaveLength(2);
    expect(markup).not.toMatch(/<button[^>]*\sdisabled/);
    // Only the chosen button spins.
    expect(markup.match(/<span[^>]*MuiCircularProgress-root/g)).toHaveLength(1);
    const buttons = buttonsOf(DecisionButtons({ pending, onDecide: () => {} }));
    expect(buttons.map(({ label }) => label)).toEqual(["Allow", "Deny"]);
  });
});

describe("ApprovalPanel", () => {
  it("says who asks for what and offers the decision", () => {
    const markup = renderToStaticMarkup(<ApprovalPanel flow="authorize" request={approval} pending={null} onDecide={() => {}} />);
    expect(markup).toContain("CloudPing CLI is asking to access your CloudPing account.");
    expect(markup).toContain("Allow it only if you started this sign-in from your terminal.");
    expect(markup).toContain("cloudping-cli");
    expect(markup).toContain("cloudping");
    expect(markup).toContain("Allow");
    expect(markup).toContain("Deny");
    expect(markup).not.toContain("MuiAlert");
    expect(markup).not.toContain("Check again");
  });

  it("names an unknown client by its id", () => {
    const markup = renderToStaticMarkup(
      <ApprovalPanel flow="device" request={{ ...approval, client_id: "other-cli" }} pending={null} onDecide={() => {}} code="WDJB-MJHT" />,
    );
    expect(markup).toContain("other-cli is asking to access your CloudPing account.");
    expect(markup).toContain("Code from terminal");
    expect(markup).toContain("WDJB-MJHT");
    expect(markup).not.toMatch(/device code/i);
  });

  it("shows a failed decision with a way to re-check the request", () => {
    const onRecheck = vi.fn();
    const failure = new Error("boom");
    const markup = renderToStaticMarkup(
      <ApprovalPanel flow="device" request={approval} pending={null} failure={failure} onDecide={() => {}} onRecheck={onRecheck} />,
    );
    expect(markup).toContain("MuiAlert-colorError");
    expect(markup).toContain("Could not reach the server. Check your connection and try again.");
    expect(markup).not.toContain("boom");
    expect(markup).toContain("Check again");
    const buttons = buttonsOf(ApprovalPanel({ flow: "device", request: approval, pending: null, failure, onDecide: () => {}, onRecheck }));
    buttons.find(({ label }) => label === "Check again")?.onClick();
    expect(onRecheck).toHaveBeenCalledTimes(1);
  });
});

describe("DeviceCodeForm", () => {
  it("labels the code field and describes what to enter", () => {
    const markup = renderToStaticMarkup(<DeviceCodeForm value="" onChange={() => {}} onSubmit={() => {}} />);
    expect(markup).toContain('for="cp-device-code"');
    expect(markup).toContain("Code from terminal");
    expect(markup).not.toMatch(/device code/i);
    expect(markup).toContain('id="cp-device-code"');
    expect(markup).toContain('name="user_code"');
    expect(markup).toContain("Enter the code from terminal, for example ABCD-EFGH.");
    expect(markup).toMatch(/autocomplete="off"/i);
    expect(markup).toMatch(/autocapitalize="characters"/i);
    expect(markup).toMatch(/spellcheck="false"/i);
    expect(markup).toMatch(/enterkeyhint="go"/i);
    expect(markup).toMatch(/<button[^>]*type="submit"[^>]*>Continue<\/button>/);
    expect(markup).not.toContain('aria-invalid="true"');
  });

  it("marks the field invalid and explains why", () => {
    const markup = renderToStaticMarkup(
      <DeviceCodeForm value="AB" error="Enter the code from terminal: 4–32 letters or digits, hyphens allowed." onChange={() => {}} onSubmit={() => {}} />,
    );
    expect(markup).toContain('aria-invalid="true"');
    expect(markup).toContain("4–32 letters or digits, hyphens allowed.");
    expect(markup).not.toContain("for example ABCD-EFGH");
    // The helper text is what the field is described by.
    const describedBy = /aria-describedby="([^"]+)"/.exec(markup)?.[1];
    expect(describedBy).toBeTruthy();
    expect(markup).toContain(`id="${describedBy}"`);
  });

  it("reports typing and submits without reloading the page", () => {
    const onChange = vi.fn();
    const onSubmit = vi.fn();
    const elements = elementsOf(DeviceCodeForm({ value: "", onChange, onSubmit }));
    const [field] = withProps<{ onChange: (event: { target: { value: string } }) => void }>(elements, (props) => typeof props.onChange === "function");
    field.onChange({ target: { value: "wdjb" } });
    expect(onChange).toHaveBeenCalledWith("wdjb");
    const [form] = withProps<{ onSubmit: (event: { preventDefault: () => void }) => void }>(elements, (props) => typeof props.onSubmit === "function");
    const preventDefault = vi.fn();
    form.onSubmit({ preventDefault });
    expect(preventDefault).toHaveBeenCalledTimes(1);
    expect(onSubmit).toHaveBeenCalledTimes(1);
  });
});
