"use client";

import { useState } from "react";
import { Alert, Button, CircularProgress, Stack, Typography } from "@mui/material";
import PersonOutlineRounded from "@mui/icons-material/PersonOutlineRounded";
import { buildProviderStartURL } from "@/apis/cli-auth";
import { providerLoginLabel, useSSOProviders, type SSOProvider } from "@/apis/sso-providers";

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

export interface ProviderOptionsProps {
  /** Same-origin path the Hub sends the browser back to after a successful sign-in. */
  returnTo: string;
}

/**
 * The dynamic sign-in options of the Hub, each starting its provider with `return_to` added.
 * A provider whose start URL is not a Hub path stays visible but cannot be started.
 */
export function ProviderOptions({ returnTo }: ProviderOptionsProps) {
  const { data, isError, isFetching, refetch } = useSSOProviders();
  const providers = data ?? [];
  // Any list already loaded stays on screen, including while a background refresh fails.
  const options =
    data !== undefined ? (
      providers.length > 0 ? (
        providers.map((provider) => {
          const startURL = buildProviderStartURL(provider.start_url, returnTo);
          return (
            <Button
              key={provider.id}
              variant="outlined"
              size="large"
              fullWidth
              disabled={startURL === null}
              startIcon={<ProviderIcon provider={provider} />}
              onClick={() => {
                if (startURL !== null) window.location.assign(startURL);
              }}
              sx={{ justifyContent: "flex-start", px: 2.5, color: "var(--cp-text)" }}
            >
              {providerLoginLabel(provider)}
            </Button>
          );
        })
      ) : (
        <Typography variant="body2" color="text.secondary" textAlign="center">
          No sign-in methods are enabled on this server.
        </Typography>
      )
    ) : isError ? (
      <Stack spacing={1.5} alignItems="center">
        <Alert severity="error">
          Could not load the sign-in options for this server. Check your connection and try again.
        </Alert>
        <Button variant="outlined" onClick={() => void refetch()} disabled={isFetching}>
          Retry
        </Button>
      </Stack>
    ) : (
      <Stack spacing={1.5} alignItems="center" role="status">
        <CircularProgress size={24} />
        <Typography variant="body2" color="text.secondary">
          Loading sign-in options…
        </Typography>
      </Stack>
    );
  return <Stack spacing={1.25}>{options}</Stack>;
}
