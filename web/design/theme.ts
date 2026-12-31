import { createTheme } from "@mui/material/styles";
import { dark, light, type Tokens } from "./tokens";

export const fontSans =
  "var(--font-geist-sans), system-ui, -apple-system, 'Segoe UI', Roboto, 'Helvetica Neue', Arial, sans-serif";
export const fontMono =
  "var(--font-geist-mono), ui-monospace, SFMono-Regular, Menlo, Consolas, monospace";

export const radius = { control: 10, card: 14, sheet: 16 } as const;

function palette(tokens: Tokens) {
  return {
    primary: { main: tokens.accent, dark: tokens.accentHover, light: tokens.accent, contrastText: tokens.onAccent },
    secondary: { main: tokens.text2, contrastText: tokens.surface },
    success: { main: tokens.success, contrastText: tokens.onAccent },
    warning: { main: tokens.warning, contrastText: tokens.onAccent },
    error: { main: tokens.danger, contrastText: "#ffffff" },
    info: { main: tokens.info, contrastText: tokens.onAccent },
    background: { default: tokens.page, paper: tokens.surface },
    text: { primary: tokens.text, secondary: tokens.text2, disabled: tokens.text3 },
    divider: tokens.border,
    action: {
      hover: tokens === light ? "rgba(16,24,40,0.05)" : "rgba(255,255,255,0.06)",
      selected: tokens === light ? "rgba(16,24,40,0.08)" : "rgba(255,255,255,0.10)",
      disabled: tokens.text3,
      disabledBackground: tokens.surface2,
    },
  };
}

// One visual language for every control: outlined inputs with labels above,
// non-uppercase buttons, 1px borders instead of elevation.
export const appTheme = createTheme({
  cssVariables: { colorSchemeSelector: "data-mui-color-scheme" },
  colorSchemes: {
    light: { palette: palette(light) },
    dark: { palette: palette(dark) },
  },
  typography: {
    fontFamily: fontSans,
    fontSize: 14,
    h1: { fontSize: 24, fontWeight: 650, letterSpacing: "-0.02em" },
    h2: { fontSize: 20, fontWeight: 650, letterSpacing: "-0.015em" },
    h3: { fontSize: 17, fontWeight: 600 },
    h4: { fontSize: 15, fontWeight: 600 },
    h5: { fontSize: 14, fontWeight: 600 },
    h6: { fontSize: 13, fontWeight: 600 },
    subtitle1: { fontSize: 14, fontWeight: 600 },
    subtitle2: { fontSize: 13, fontWeight: 600 },
    body1: { fontSize: 14, lineHeight: 1.55 },
    body2: { fontSize: 13, lineHeight: 1.5 },
    caption: { fontSize: 12, lineHeight: 1.4 },
    button: { fontSize: 14, fontWeight: 600, textTransform: "none", letterSpacing: 0 },
  },
  shape: { borderRadius: radius.control },
  components: {
    MuiPaper: { styleOverrides: { root: { backgroundImage: "none" } } },
    MuiCard: {
      styleOverrides: {
        root: {
          borderRadius: radius.card,
          border: "1px solid var(--cp-border)",
          boxShadow: "none",
          backgroundColor: "var(--cp-surface)",
          backgroundImage: "none",
        },
      },
    },
    MuiButton: {
      defaultProps: { disableElevation: true },
      styleOverrides: {
        root: { textTransform: "none", fontWeight: 600, borderRadius: radius.control, minHeight: 36, paddingInline: 14, gap: 6 },
        sizeSmall: { minHeight: 30, paddingInline: 10, fontSize: 13 },
        sizeLarge: { minHeight: 44, paddingInline: 20, fontSize: 15 },
        containedPrimary: {
          boxShadow: "none",
          "&:hover": { boxShadow: "none", backgroundColor: "var(--cp-accent-hover)" },
        },
        outlined: {
          borderColor: "var(--cp-border-strong)",
          color: "var(--cp-text)",
          "&:hover": { borderColor: "var(--cp-text-3)", backgroundColor: "var(--cp-surface-2)" },
        },
        text: {
          color: "var(--cp-text-2)",
          "&:hover": { backgroundColor: "var(--cp-surface-2)", color: "var(--cp-text)" },
        },
      },
    },
    MuiIconButton: {
      styleOverrides: {
        root: {
          width: 36,
          height: 36,
          borderRadius: radius.control,
          color: "var(--cp-text-2)",
          "&:hover": { backgroundColor: "var(--cp-surface-2)", color: "var(--cp-text)" },
        },
        sizeSmall: { width: 30, height: 30 },
      },
    },
    MuiOutlinedInput: {
      styleOverrides: {
        root: {
          borderRadius: radius.control,
          backgroundColor: "var(--cp-surface)",
          "& .MuiOutlinedInput-notchedOutline": { borderColor: "var(--cp-border)" },
          "&:hover .MuiOutlinedInput-notchedOutline": { borderColor: "var(--cp-border-strong)" },
          "&.Mui-focused .MuiOutlinedInput-notchedOutline": { borderColor: "var(--cp-accent)", borderWidth: 1.5 },
          "&.Mui-focused": { boxShadow: "0 0 0 3px var(--cp-accent-soft)" },
          "&.Mui-error .MuiOutlinedInput-notchedOutline": { borderColor: "var(--cp-danger)" },
        },
        input: {
          padding: "10px 12px",
          fontSize: 14,
          "&::placeholder": { color: "var(--cp-text-3)", opacity: 1 },
          "&::-webkit-outer-spin-button, &::-webkit-inner-spin-button": { WebkitAppearance: "none", margin: 0 },
          "&[type=number]": { MozAppearance: "textfield" },
        },
      },
    },
    MuiChip: {
      styleOverrides: {
        root: { borderRadius: 999, fontWeight: 500, height: 26, fontSize: 12.5 },
        filled: { backgroundColor: "var(--cp-surface-2)", color: "var(--cp-text)" },
      },
    },
    MuiDialog: {
      styleOverrides: {
        paper: {
          borderRadius: radius.sheet,
          border: "1px solid var(--cp-border)",
          boxShadow: "var(--cp-shadow)",
          backgroundImage: "none",
        },
      },
    },
    MuiBackdrop: {
      styleOverrides: { root: { backgroundColor: "rgba(8,10,14,0.5)", backdropFilter: "blur(2px)" } },
    },
    MuiDrawer: { styleOverrides: { paper: { backgroundImage: "none" } } },
    MuiMenu: {
      styleOverrides: {
        paper: {
          borderRadius: 12,
          border: "1px solid var(--cp-border)",
          boxShadow: "var(--cp-shadow)",
          marginTop: 6,
        },
      },
    },
    MuiMenuItem: {
      styleOverrides: {
        root: { fontSize: 14, borderRadius: 8, marginInline: 4, minHeight: 38, "&:hover": { backgroundColor: "var(--cp-surface-2)" } },
      },
    },
    MuiTooltip: {
      styleOverrides: {
        tooltip: { backgroundColor: "#111827", fontSize: 12, borderRadius: 8, padding: "6px 10px" },
        arrow: { color: "#111827" },
      },
    },
    MuiAlert: {
      styleOverrides: {
        root: { borderRadius: 12, fontSize: 13.5, border: "1px solid", paddingBlock: 6 },
        standardError: { borderColor: "var(--cp-danger)", backgroundColor: "var(--cp-lat-poor-bg)", color: "var(--cp-text)" },
        standardWarning: { borderColor: "var(--cp-warning)", backgroundColor: "var(--cp-lat-fair-bg)", color: "var(--cp-text)" },
        standardInfo: { borderColor: "var(--cp-border)", backgroundColor: "var(--cp-surface-2)", color: "var(--cp-text)" },
        standardSuccess: { borderColor: "var(--cp-success)", backgroundColor: "var(--cp-lat-excellent-bg)", color: "var(--cp-text)" },
        icon: { color: "inherit" },
      },
    },
    MuiTableCell: {
      styleOverrides: {
        root: { borderBottom: "1px solid var(--cp-border)", padding: "10px 12px", fontSize: 13 },
        head: { color: "var(--cp-text-2)", fontWeight: 600, fontSize: 12 },
      },
    },
    MuiLink: {
      defaultProps: { underline: "hover" },
      styleOverrides: { root: { color: "var(--cp-accent)" } },
    },
    MuiSwitch: { defaultProps: { size: "small" } },
  },
});
