"use client";

import type { ReactNode } from "react";
import { Alert, AlertTitle, Box, Button, Card, CircularProgress, Stack, Typography } from "@mui/material";
import { BrandMark } from "@/components/BrandMark";

export interface AuthCardProps {
  title: string;
  description?: ReactNode;
  children: ReactNode;
}

/** The centered brand card every CLI sign-in page shares. */
export function AuthCard({ title, description, children }: AuthCardProps) {
  return (
    <Box
      component="main"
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
              {title}
            </Typography>
            {description ? (
              <Typography variant="body2" color="text.secondary">
                {description}
              </Typography>
            ) : null}
          </Stack>
          {children}
        </Stack>
      </Card>
    </Box>
  );
}

/** Progress indicator with a label screen readers announce. */
export function AuthLoading({ label }: { label: string }) {
  return (
    <Stack spacing={1.5} alignItems="center" role="status">
      <CircularProgress size={24} />
      <Typography variant="body2" color="text.secondary">
        {label}
      </Typography>
    </Stack>
  );
}

export interface AuthErrorProps {
  message: string;
  /** Omitted when retrying cannot help. */
  onRetry?: () => void;
  retrying?: boolean;
  retryLabel?: string;
}

export function AuthError({ message, onRetry, retrying = false, retryLabel = "Retry" }: AuthErrorProps) {
  return (
    <Stack spacing={1.5} alignItems="center">
      <Alert severity="error">{message}</Alert>
      {onRetry ? (
        <Button variant="outlined" onClick={onRetry} disabled={retrying}>
          {retryLabel}
        </Button>
      ) : null}
    </Stack>
  );
}

export interface AuthNoticeProps {
  severity?: "info" | "success" | "warning";
  title: string;
  children: ReactNode;
}

/** A terminal state of the sign-in: nothing on the page is waiting for input. */
export function AuthNotice({ severity = "info", title, children }: AuthNoticeProps) {
  return (
    <Alert severity={severity}>
      <AlertTitle>{title}</AlertTitle>
      {children}
    </Alert>
  );
}
