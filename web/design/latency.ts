// Absolute latency bands. Color is only a cue: the number is always visible.

export type LatencyBand = "excellent" | "good" | "fair" | "poor" | "none";

export const latencyBands: { band: LatencyBand; label: string; fg: string; bg: string }[] = [
  { band: "excellent", label: "< 50 ms", fg: "var(--cp-lat-excellent-fg)", bg: "var(--cp-lat-excellent-bg)" },
  { band: "good", label: "50–120 ms", fg: "var(--cp-lat-good-fg)", bg: "var(--cp-lat-good-bg)" },
  { band: "fair", label: "120–250 ms", fg: "var(--cp-lat-fair-fg)", bg: "var(--cp-lat-fair-bg)" },
  { band: "poor", label: "≥ 250 ms", fg: "var(--cp-lat-poor-fg)", bg: "var(--cp-lat-poor-bg)" },
];

export function latencyBand(average?: number): LatencyBand {
  if (average === undefined || !Number.isFinite(average)) return "none";
  if (average < 50) return "excellent";
  if (average < 120) return "good";
  if (average < 250) return "fair";
  return "poor";
}

export function latencyColors(average?: number): { fg: string; bg: string } {
  return latencyBands.find((entry) => entry.band === latencyBand(average)) ?? { fg: "var(--cp-text-2)", bg: "transparent" };
}

