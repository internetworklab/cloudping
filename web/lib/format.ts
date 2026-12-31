/** Display helpers shared by every view. Pure functions, no React. */

export function formatRTT(milliseconds?: number): string {
  if (typeof milliseconds !== "number" || !Number.isFinite(milliseconds)) return "—";
  if (milliseconds < 10) return milliseconds.toFixed(2);
  if (milliseconds < 100) return milliseconds.toFixed(1);
  return Math.round(milliseconds).toString();
}

export function formatLoss(percent: number): string {
  if (!Number.isFinite(percent) || percent <= 0) return "0%";
  if (percent < 1) return "<1%";
  return `${Math.round(percent)}%`;
}

export function formatDuration(milliseconds: number): string {
  if (!Number.isFinite(milliseconds) || milliseconds <= 0) return "—";
  if (milliseconds < 1000) return `${Math.round(milliseconds)} ms`;
  if (milliseconds < 60_000) {
    const seconds = milliseconds / 1000;
    return `${Number.isInteger(seconds) ? seconds : seconds.toFixed(1)} s`;
  }
  const minutes = milliseconds / 60_000;
  return `${Number.isInteger(minutes) ? minutes : minutes.toFixed(1)} min`;
}

export function formatRelativeTime(iso?: string, now = Date.now()): string {
  if (!iso) return "";
  const timestamp = Date.parse(iso);
  if (Number.isNaN(timestamp)) return "";
  const seconds = Math.max(0, now - timestamp) / 1000;
  if (seconds < 45) return "just now";
  if (seconds < 3600) return `${Math.round(seconds / 60)} min ago`;
  if (seconds < 86_400) return `${Math.round(seconds / 3600)} h ago`;
  if (seconds < 7 * 86_400) return `${Math.round(seconds / 86_400)} d ago`;
  return new Date(timestamp).toLocaleDateString(undefined, { month: "short", day: "numeric" });
}

export function formatDateTime(iso?: string): string {
  if (!iso) return "—";
  const timestamp = Date.parse(iso);
  return Number.isNaN(timestamp) ? "—" : new Date(timestamp).toLocaleString();
}

/** ISO 3166-1 alpha-2 to flag emoji; empty when the code is missing or malformed. */
export function flagEmoji(countryCode?: string): string {
  if (!countryCode || !/^[a-zA-Z]{2}$/.test(countryCode)) return "";
  return String.fromCodePoint(
    ...Array.from(countryCode.toUpperCase()).map((character) => 0x1f1e6 + character.charCodeAt(0) - 65),
  );
}

export function formatCoordinates(exact?: { Latitude: number; Longitude: number } | null): string | undefined {
  if (!exact || !Number.isFinite(exact.Latitude) || !Number.isFinite(exact.Longitude)) return undefined;
  return `${exact.Latitude.toFixed(4)}, ${exact.Longitude.toFixed(4)}`;
}

export function countLabel(count: number, singular: string, plural = `${singular}s`): string {
  return `${count} ${count === 1 ? singular : plural}`;
}

