// Single source of truth for the v2 palette. The same values feed the MUI
// theme (as real colors) and CSS custom properties (for sx and plain CSS).

export const light = {
  page: "#f5f6f8",
  surface: "#ffffff",
  surface2: "#eef0f4",
  surface3: "#e3e6ec",
  border: "#dfe3e9",
  borderStrong: "#c6ccd6",
  text: "#101828",
  text2: "#475467",
  text3: "#667085",
  accent: "#2563eb",
  accentHover: "#1d4ed8",
  accentSoft: "rgba(37,99,235,0.14)",
  onAccent: "#ffffff",
  success: "#059669",
  warning: "#b45309",
  danger: "#d92d20",
  info: "#2563eb",
  latExcellentFg: "#047857",
  latExcellentBg: "#ecfdf5",
  latGoodFg: "#3f6212",
  latGoodBg: "#f7fee7",
  latFairFg: "#b45309",
  latFairBg: "#fffbeb",
  latPoorFg: "#be123c",
  latPoorBg: "#fff1f2",
  asn1: "#d92d20",
  asn2: "#3e63dd",
  asn3: "#1f8f5f",
  asn4: "#c2410c",
  asn5: "#7c3aed",
  asn6: "#0e7490",
  asn7: "#be185d",
  asn8: "#4d7c0f",
  shadow: "0 12px 32px rgba(16,24,40,0.14), 0 2px 6px rgba(16,24,40,0.08)",
} as const;

export const dark = {
  page: "#0b0d11",
  surface: "#12151b",
  surface2: "#1a1e26",
  surface3: "#242a35",
  border: "#272c36",
  borderStrong: "#3a4250",
  text: "#e7eaf0",
  text2: "#9aa4b5",
  text3: "#7a8598",
  accent: "#60a5fa",
  accentHover: "#93c5fd",
  accentSoft: "rgba(96,165,250,0.20)",
  onAccent: "#0b0d11",
  success: "#34d399",
  warning: "#fbbf24",
  danger: "#f97066",
  info: "#60a5fa",
  latExcellentFg: "#34d399",
  latExcellentBg: "rgba(16,185,129,0.15)",
  latGoodFg: "#bef264",
  latGoodBg: "rgba(132,204,22,0.15)",
  latFairFg: "#fbbf24",
  latFairBg: "rgba(245,158,11,0.15)",
  latPoorFg: "#fb7185",
  latPoorBg: "rgba(244,63,94,0.15)",
  asn1: "#ff8b80",
  asn2: "#8da4ff",
  asn3: "#5fd0a0",
  asn4: "#ffb07a",
  asn5: "#b79cff",
  asn6: "#6fd3e6",
  asn7: "#ff9ac6",
  asn8: "#b4d86a",
  shadow: "0 18px 44px rgba(0,0,0,0.55), 0 2px 8px rgba(0,0,0,0.4)",
} as const;

// Same keys in both schemes; values are plain CSS color/shadow strings.
export type Tokens = { readonly [K in keyof typeof light]: string };

function kebab(key: string): string {
  return key.replace(/[A-Z0-9]/g, (character) => `-${character.toLowerCase()}`);
}

/** CSS custom property reference, e.g. `var(--cp-surface-2)`. */
export function cssVar(key: keyof Tokens): string {
  return `var(--cp-${kebab(key)})`;
}

function declarations(tokens: Tokens): string {
  return Object.entries(tokens).map(([key, value]) => `--cp-${kebab(key)}:${value}`).join(";");
}

/** Rendered once into <head>; the dark block follows MUI's color-scheme attribute. */
export function tokenVarsCSS(): string {
  return `:root,[data-mui-color-scheme="light"]{${declarations(light)}}[data-mui-color-scheme="dark"]{${declarations(dark)}}`;
}
