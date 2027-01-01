"use client";

import { useState } from "react";
import { Alert, Box, Button, Card, CircularProgress, Stack, Typography } from "@mui/material";
import PersonOutlineRounded from "@mui/icons-material/PersonOutlineRounded";
import { providerLoginLabel, useSSOProviders, type SSOProvider } from "@/apis/sso-providers";
import { BrandMark } from "@/components/BrandMark";
import { siteName } from "@/lib/site";

const ICON_SIZE = 20;

// Provider icons are decorative data URLs from the Hub. A generic glyph stands in when the
// Hub sends no usable icon or the image fails to load.
function ProviderIcon({ provider }: { provider: SSOProvider }) {
  const [failedIcon, setFailedIcon] = useState<string | null>(null);
  const icon = provider.icon_data_url;
  if (!icon || failedIcon === icon) {
    return <PersonOutlineRounded sx={{ fontSize: ICON_SIZE }} />;
  }
  return (
    // eslint-disable-next-line @next/next/no-img-element -- inline data URLs cannot go through next/image
    <img
      src={icon}
      alt=""
      aria-hidden="true"
      width={ICON_SIZE}
      height={ICON_SIZE}
      onError={() => setFailedIcon(icon)}
      style={{ width: ICON_SIZE, height: ICON_SIZE, objectFit: "contain", display: "block", flexShrink: 0 }}
    />
  );
}

function LoadingOptions() {
  return (
    <Stack spacing={1.5} alignItems="center" role="status">
      <CircularProgress size={24} />
      <Typography variant="body2" color="text.secondary">
        Loading sign-in options…
      </Typography>
    </Stack>
  );
}

function LoadFailure({ retrying, onRetry }: { retrying: boolean; onRetry: () => void }) {
  return (
    <Stack spacing={1.5} alignItems="center">
      <Alert severity="error">
        Could not load the sign-in options for this server. Check your connection and try again.
      </Alert>
      <Button variant="outlined" onClick={onRetry} disabled={retrying}>
        Retry
      </Button>
    </Stack>
  );
}

export default function LoginPage() {
  const { data, isError, isFetching, refetch } = useSSOProviders();
  const providers = data ?? [];
  // Any list already loaded stays on screen, including while a background refresh fails.
  const options =
    data !== undefined ? (
      providers.length > 0 ? (
        providers.map((provider) => (
          <Button
            key={provider.id}
            variant="outlined"
            size="large"
            fullWidth
            startIcon={<ProviderIcon provider={provider} />}
            onClick={() => window.location.assign(provider.start_url)}
            sx={{ justifyContent: "flex-start", px: 2.5, color: "var(--cp-text)" }}
          >
            {providerLoginLabel(provider)}
          </Button>
        ))
      ) : (
        <Typography variant="body2" color="text.secondary" textAlign="center">
          No sign-in methods are enabled on this server.
        </Typography>
      )
    ) : isError ? (
      <LoadFailure retrying={isFetching} onRetry={() => void refetch()} />
    ) : (
      <LoadingOptions />
    );
  return (
    <Box
      sx={{
        minHeight: "100vh",
        display: "grid",
        placeItems: "center",
        px: 2,
        py: 6,
        backgroundColor: "var(--cp-page)",
      }}
    >
      <Card sx={{ width: "100%", maxWidth: 380, p: { xs: 3, sm: 4 } }}>
        <Stack spacing={3}>
          <Stack spacing={1.25} alignItems="center" textAlign="center">
            <BrandMark />
            <Typography component="h1" sx={{ fontSize: 20, fontWeight: 650, letterSpacing: "-0.015em" }}>
              Sign in to {siteName}
            </Typography>
            <Typography variant="body2" color="text.secondary">
              Choose how you would like to continue.
            </Typography>
          </Stack>
          <Stack spacing={1.25}>{options}</Stack>
        </Stack>
      </Card>
    </Box>
  );
}
