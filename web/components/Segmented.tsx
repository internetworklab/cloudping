"use client";

import { Box, ButtonBase } from "@mui/material";

export interface SegmentOption<T extends string> {
  value: T;
  label: string;
  icon?: React.ReactNode;
}

// The one segmented control used everywhere (tool switch, protocol, IP version...).
export function Segmented<T extends string>(props: {
  options: SegmentOption<T>[];
  value: T;
  onChange: (value: T) => void;
  ariaLabel: string;
  size?: "sm" | "md";
  fullWidth?: boolean;
}) {
  const { options, value, onChange, ariaLabel, size = "md", fullWidth = false } = props;
  return (
    <Box
      role="radiogroup"
      aria-label={ariaLabel}
      className="cp-scroll"
      sx={{
        display: fullWidth ? "flex" : "inline-flex",
        maxWidth: "100%",
        overflowX: "auto",
        p: 0.5,
        gap: 0.5,
        borderRadius: "12px",
        border: "1px solid var(--cp-border)",
        backgroundColor: "var(--cp-surface-2)",
        ...(fullWidth ? { "& > *": { flex: 1 } } : {}),
      }}
    >
      {options.map((option) => {
        const selected = option.value === value;
        return (
          <ButtonBase
            key={option.value}
            role="radio"
            aria-checked={selected}
            onClick={() => onChange(option.value)}
            sx={{
              display: "flex",
              alignItems: "center",
              justifyContent: "center",
              gap: 0.75,
              px: size === "sm" ? 1.25 : 1.75,
              minHeight: size === "sm" ? 30 : 36,
              borderRadius: "9px",
              fontSize: size === "sm" ? 13 : 13.5,
              fontWeight: selected ? 600 : 500,
              whiteSpace: "nowrap",
              color: selected ? "var(--cp-text)" : "var(--cp-text-2)",
              backgroundColor: selected ? "var(--cp-surface)" : "transparent",
              boxShadow: selected ? "0 1px 2px rgba(16,24,40,0.14), 0 0 0 1px var(--cp-border)" : "none",
              transition: "background-color 120ms ease, color 120ms ease",
              "&:hover": { color: "var(--cp-text)" },
              "&:focus-visible": { outline: "2px solid var(--cp-accent)", outlineOffset: 1 },
              "& .MuiSvgIcon-root": { fontSize: 18 },
            }}
          >
            {option.icon}
            {option.label}
          </ButtonBase>
        );
      })}
    </Box>
  );
}

