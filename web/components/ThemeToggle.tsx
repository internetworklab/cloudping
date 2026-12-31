"use client";

import { IconButton, Tooltip, useColorScheme } from "@mui/material";
import ContrastRounded from "@mui/icons-material/ContrastRounded";
import DarkModeOutlined from "@mui/icons-material/DarkModeOutlined";
import LightModeOutlined from "@mui/icons-material/LightModeOutlined";
import { useHydrated } from "@/lib/useHydrated";

const order = ["system", "light", "dark"] as const;
const labels = { system: "System", light: "Light", dark: "Dark" } as const;

export function ThemeToggle() {
  const { mode, setMode } = useColorScheme();
  const hydrated = useHydrated();
  // The first client render matches the server (system); the stored mode applies after mount.
  const current = hydrated ? ((mode ?? "system") as (typeof order)[number]) : "system";
  return (
    <Tooltip title={`Theme: ${labels[current]}`}>
      <IconButton
        aria-label={`Theme: ${labels[current]}`}
        onClick={() => setMode(order[(order.indexOf(current) + 1) % order.length])}
      >
        {current === "light" ? (
          <LightModeOutlined fontSize="small" />
        ) : current === "dark" ? (
          <DarkModeOutlined fontSize="small" />
        ) : (
          <ContrastRounded fontSize="small" />
        )}
      </IconButton>
    </Tooltip>
  );
}
