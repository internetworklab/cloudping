"use client";

import { Box, Stack, Typography } from "@mui/material";
import { BrandMark } from "@/components/BrandMark";
import { AccountMenu } from "@/components/AccountMenu";
import { ThemeToggle } from "@/components/ThemeToggle";
import { siteName } from "@/lib/site";

export function SiteHeader() {
  return (
    <Box
      component="header"
      sx={{
        position: "sticky",
        top: 0,
        zIndex: (theme) => theme.zIndex.appBar,
        borderBottom: "1px solid var(--cp-border)",
        backgroundColor: "color-mix(in srgb, var(--cp-surface) 88%, transparent)",
        backdropFilter: "blur(10px)",
      }}
    >
      <Stack
        direction="row"
        alignItems="center"
        justifyContent="space-between"
        spacing={2}
        sx={{ maxWidth: 1280, mx: "auto", px: { xs: 2, sm: 3 }, height: 56 }}
      >
        <Stack direction="row" alignItems="center" spacing={1.25}>
          <BrandMark />
          <Typography sx={{ fontSize: 16, fontWeight: 650, letterSpacing: "-0.01em" }}>
            {siteName}
          </Typography>
        </Stack>
        <Stack direction="row" alignItems="center" spacing={0.5}>
          <ThemeToggle />
          <AccountMenu />
        </Stack>
      </Stack>
    </Box>
  );
}
