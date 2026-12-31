import { defaultRouteQueryType, type RouteQueryType } from "../apis/types";

// Composer state that survives reloads. Targets are intentionally not kept:
// after a run the result is on screen and the field is ready for the next idea.

export type Tool = "ping" | "traceroute" | "ip" | "route";

export interface ProbeOptions {
  protocol: "icmp" | "udp";
  ipVersion: "any" | "v4" | "v6";
  count: string;
  continuous: boolean;
  intervalMS: string;
  timeoutMS: string;
  firstTTL: string;
  maxHops: string;
}

export const defaultProbeOptions: ProbeOptions = {
  protocol: "icmp",
  ipVersion: "any",
  count: "4",
  continuous: false,
  intervalMS: "1000",
  timeoutMS: "3000",
  firstTTL: "1",
  maxHops: "30",
};

export interface ComposerDraft {
  tool: Tool;
  /** null means every capable location. */
  sources: string[] | null;
  options: ProbeOptions;
  /** null means every IP information provider. */
  ipProviders: string[] | null;
  routeType: RouteQueryType;
}

export const defaultDraft: ComposerDraft = {
  tool: "ping",
  sources: null,
  options: defaultProbeOptions,
  ipProviders: null,
  routeType: defaultRouteQueryType,
};

const STORAGE_KEY = "cloudping.composer.v2";

export function loadDraft(): ComposerDraft {
  if (typeof window === "undefined") return defaultDraft;
  try {
    const raw = window.localStorage.getItem(STORAGE_KEY);
    if (!raw) return defaultDraft;
    const parsed = JSON.parse(raw) as Partial<ComposerDraft> | null;
    if (!parsed || typeof parsed !== "object") return defaultDraft;
    return {
      ...defaultDraft,
      ...parsed,
      options: { ...defaultProbeOptions, ...(parsed.options ?? {}) },
    };
  } catch {
    return defaultDraft;
  }
}

export function saveDraft(draft: ComposerDraft): void {
  if (typeof window === "undefined") return;
  try {
    window.localStorage.setItem(STORAGE_KEY, JSON.stringify(draft));
  } catch {
    // Private mode or a full quota: the draft is a convenience, not a requirement.
  }
}
