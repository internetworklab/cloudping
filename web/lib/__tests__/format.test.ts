import { describe, expect, it } from "vitest";
import { flagEmoji, formatDuration, formatLoss, formatRelativeTime, formatRTT } from "../format";

describe("formatRTT", () => {
  it("keeps precision where it matters", () => {
    expect(formatRTT(5.234)).toBe("5.23");
    expect(formatRTT(10)).toBe("10.0");
    expect(formatRTT(17.5)).toBe("17.5");
    expect(formatRTT(123.4)).toBe("123");
  });

  it("renders a dash without a value", () => {
    expect(formatRTT(undefined)).toBe("—");
    expect(formatRTT(Number.NaN)).toBe("—");
  });
});

describe("formatLoss", () => {
  it("rounds and never shows a negative loss", () => {
    expect(formatLoss(0)).toBe("0%");
    expect(formatLoss(-1)).toBe("0%");
    expect(formatLoss(0.4)).toBe("<1%");
    expect(formatLoss(25)).toBe("25%");
    expect(formatLoss(49.6)).toBe("50%");
  });
});

describe("formatDuration", () => {
  it("switches units", () => {
    expect(formatDuration(500)).toBe("500 ms");
    expect(formatDuration(1000)).toBe("1 s");
    expect(formatDuration(1500)).toBe("1.5 s");
    expect(formatDuration(120_000)).toBe("2 min");
    expect(formatDuration(0)).toBe("—");
  });
});

describe("flagEmoji", () => {
  it("converts alpha-2 codes only", () => {
    expect(flagEmoji("us")).toBe("🇺🇸");
    expect(flagEmoji("DE")).toBe("🇩🇪");
    expect(flagEmoji("USA")).toBe("");
    expect(flagEmoji(undefined)).toBe("");
  });
});

describe("formatRelativeTime", () => {
  const start = Date.parse("2026-01-01T00:00:00Z");
  // An event that happened `seconds` before `start`.
  const at = (seconds: number) => formatRelativeTime(new Date(start - seconds * 1000).toISOString(), start);

  it("describes recent instants", () => {
    expect(at(0)).toBe("just now");
    expect(at(30)).toBe("just now");
    expect(at(300)).toBe("5 min ago");
    expect(at(3 * 3600)).toBe("3 h ago");
    expect(at(2 * 86_400)).toBe("2 d ago");
  });

  it("returns an empty string for missing or invalid input", () => {
    expect(formatRelativeTime(undefined)).toBe("");
    expect(formatRelativeTime("not a date")).toBe("");
  });
});
