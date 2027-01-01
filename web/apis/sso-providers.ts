import { keepPreviousData, useQuery } from "@tanstack/react-query";

/** Broad provider categories the Hub reports today; unknown values stay plain strings. */
export type SSOProviderType = "github" | "google" | "entra_id" | "generic_oidc" | "visitor";

export interface SSOProvider {
  /** Unique instance identifier, also the React key of the login button. */
  id: string;
  /** Broad category, never an instance identifier. */
  type: SSOProviderType | string;
  /** User-visible name. */
  display_name: string;
  /** `data:image/...` URL, or "" when the Hub sent no usable icon. */
  icon_data_url: string;
  /** Hub same-origin relative path. */
  start_url: string;
  /** Ascending position of the login button; 0 when the Hub does not send one. */
  sort_order: number;
}

export const SSO_PROVIDERS_URL = "/api/login/providers";
export const SSO_PROVIDERS_REFETCH_INTERVAL_MS = 15_000;
export const ssoProvidersQueryKey = ["sso-providers"] as const;

// Never an actual origin: a start_url that resolves anywhere else is not a Hub path.
const HUB_ORIGIN_PROBE = "https://hub.invalid";

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null;
}

function isNonEmptyString(value: unknown): value is string {
  return typeof value === "string" && value.length > 0;
}

function isImageDataURL(value: unknown): value is string {
  return typeof value === "string" && /^data:image\//i.test(value);
}

function toSortOrder(value: unknown): number {
  return typeof value === "number" && Number.isFinite(value) ? value : 0;
}

function isHubRelativePath(value: string): boolean {
  if (!value.startsWith("/")) return false;
  try {
    // The URL parser also rejects the "//host" and "/\host" forms that would leave the Hub.
    return new URL(value, HUB_ORIGIN_PROBE).origin === HUB_ORIGIN_PROBE;
  } catch {
    return false;
  }
}

function toSSOProvider(entry: unknown): SSOProvider | null {
  if (!isRecord(entry)) return null;
  const id = entry["id"];
  const type = entry["type"];
  const displayName = entry["display_name"];
  const iconDataURL = entry["icon_data_url"];
  const startURL = entry["start_url"];
  const sortOrder = entry["sort_order"];
  if (!isNonEmptyString(id) || !isNonEmptyString(type) || !isNonEmptyString(displayName)) return null;
  if (!isNonEmptyString(startURL) || !isHubRelativePath(startURL)) return null;
  return {
    id,
    type,
    display_name: displayName,
    icon_data_url: isImageDataURL(iconDataURL) ? iconDataURL : "",
    start_url: startURL,
    sort_order: toSortOrder(sortOrder),
  };
}

// Ascending sort_order, then id by raw code-unit order: no locale rules and no display_name tie-break.
function compareProviders(a: SSOProvider, b: SSOProvider): number {
  if (a.sort_order !== b.sort_order) return a.sort_order < b.sort_order ? -1 : 1;
  if (a.id === b.id) return 0;
  return a.id < b.id ? -1 : 1;
}

/** Maps the frozen `{"providers":[...]}` body; a wrong top-level shape is a load failure. */
export function parseSSOProviders(body: unknown): SSOProvider[] {
  if (!isRecord(body) || !Array.isArray(body["providers"])) {
    throw new Error("Malformed sign-in provider response");
  }
  const entries: unknown[] = body["providers"];
  const providers: SSOProvider[] = [];
  const seen = new Set<string>();
  for (const entry of entries) {
    const provider = toSSOProvider(entry);
    // Unusable or repeated entries are dropped so one bad record cannot hide the others.
    if (!provider || seen.has(provider.id)) continue;
    seen.add(provider.id);
    providers.push(provider);
  }
  return providers.sort(compareProviders);
}

export async function fetchSSOProviders(signal?: AbortSignal): Promise<SSOProvider[]> {
  const response = await fetch(SSO_PROVIDERS_URL, {
    cache: "no-store",
    headers: { Accept: "application/json" },
    signal,
  });
  if (!response.ok) {
    throw new Error(`Failed to load sign-in providers: HTTP ${response.status}`);
  }
  return parseSSOProviders(await response.json());
}

export function providerLoginLabel(provider: SSOProvider): string {
  return provider.type === "visitor" ? "Continue as a visitor" : `Continue with ${provider.display_name}`;
}

export function useSSOProviders() {
  return useQuery<SSOProvider[]>({
    queryKey: ssoProvidersQueryKey,
    queryFn: ({ signal }) => fetchSSOProviders(signal),
    // The Hub hot-reloads its provider set, so poll and re-check whenever the tab regains focus.
    refetchInterval: SSO_PROVIDERS_REFETCH_INTERVAL_MS,
    refetchOnWindowFocus: true,
    // Keep the last good list while a refresh runs or fails; Retry and the next tick recover.
    placeholderData: keepPreviousData,
    retry: false,
  });
}
