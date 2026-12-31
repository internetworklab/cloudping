"use client";

import { Box } from "@mui/material";

// A pulse line on an accent tile: the mark used in the header and on the login page.
export function BrandMark() {
  return (
    <Box
      sx={{
        width: 28,
        height: 28,
        flexShrink: 0,
        borderRadius: "8px",
        display: "grid",
        placeItems: "center",
        backgroundColor: "var(--cp-accent)",
        color: "var(--cp-on-accent)",
      }}
    >
      <svg
        width="18"
        height="18"
        viewBox="0 0 24 24"
        fill="none"
        stroke="currentColor"
        strokeWidth="2.4"
        strokeLinecap="round"
        strokeLinejoin="round"
        aria-hidden="true"
      >
        <path d="M3 12h4l2.5-6 5 12 2.5-6H21" />
      </svg>
    </Box>
  );
}

