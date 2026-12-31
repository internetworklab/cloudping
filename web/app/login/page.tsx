"use client";

import {
  Box,
  Button,
  Card,
  Stack,
  SvgIcon,
  Typography,
  useColorScheme,
  useMediaQuery,
} from "@mui/material";
import MicrosoftIcon from "@mui/icons-material/Microsoft";
import PersonOutlineRounded from "@mui/icons-material/PersonOutlineRounded";
import Image from "next/image";
import { BrandMark } from "@/components/BrandMark";
import { siteName } from "@/lib/site";
import { useHydrated } from "@/lib/useHydrated";
import iedonLoginSVG from "./iedon-login.svg";
import kioubitLoginSVGDark from "./kioubit-login-dark.svg";
import kioubitLoginSVGLight from "./kioubit-login-light.svg";

function GitHubIcon(props: React.ComponentProps<typeof SvgIcon>) {
  return (
    <SvgIcon {...props} viewBox="0 0 24 24">
      <path d="M12 1.27a11 11 0 00-3.48 21.46c.55.1.75-.23.75-.53v-1.85c-3.03.65-3.67-1.45-3.67-1.45-.5-1.27-1.21-1.6-1.21-1.6-.98-.67.08-.65.08-.65 1.09.08 1.66 1.12 1.66 1.12.96 1.65 2.52 1.18 3.14.9.1-.7.38-1.18.68-1.45-2.42-.27-4.96-1.21-4.96-5.37 0-1.19.42-2.16 1.12-2.92-.11-.28-.49-1.38.11-2.88 0 0 .91-.29 2.97 1.11a10.32 10.32 0 015.42 0c2.06-1.4 2.97-1.11 2.97-1.11.59 1.5.21 2.6.11 2.88.69.76 1.12 1.73 1.12 2.92 0 4.17-2.55 5.1-4.97 5.37.39.33.74.99.74 1.99v2.95c0 .3.2.64.75.53A11 11 0 0012 1.27z" />
    </SvgIcon>
  );
}

function GoogleIcon(props: React.ComponentProps<typeof SvgIcon>) {
  return (
    <SvgIcon {...props} viewBox="0 0 24 24">
      <path
        d="M22.56 12.25c0-.78-.07-1.53-.2-2.25H12v4.26h5.92a5.06 5.06 0 01-2.2 3.32v2.77h3.57c2.08-1.92 3.28-4.74 3.28-8.1z"
        fill="#4285F4"
      />
      <path
        d="M12 23c2.97 0 5.46-.98 7.28-2.66l-3.57-2.77c-.98.66-2.23 1.06-3.71 1.06-2.86 0-5.29-1.93-6.16-4.53H2.18v2.84C3.99 20.53 7.7 23 12 23z"
        fill="#34A853"
      />
      <path
        d="M5.84 14.09c-.22-.66-.35-1.36-.35-2.09s.13-1.43.35-2.09V7.07H2.18C1.43 8.55 1 10.22 1 12s.43 3.45 1.18 4.93l2.85-2.22.81-.62z"
        fill="#FBBC05"
      />
      <path
        d="M12 5.38c1.62 0 3.06.56 4.21 1.64l3.15-3.15C17.45 2.09 14.97 1 12 1 7.7 1 3.99 3.47 2.18 7.07l3.66 2.84c.87-2.6 3.3-4.53 6.16-4.53z"
        fill="#EA4335"
      />
    </SvgIcon>
  );
}

function KioubitLoginIcon() {
  const prefersDark = useMediaQuery("(prefers-color-scheme: dark)");
  const { mode } = useColorScheme();
  const hydrated = useHydrated();
  // The first render matches the server; the scheme-specific asset follows after mount.
  const dark = hydrated && (mode === "dark" || (mode !== "light" && prefersDark));
  return (
    <Image
      width={20}
      height={20}
      alt=""
      src={dark ? kioubitLoginSVGDark : kioubitLoginSVGLight}
    />
  );
}

interface LoginOption {
  name: string;
  icon: () => React.ReactNode;
  label: string;
  loginURL: string;
}

// Public environment entries act only as provider feature flags. Every
// authentication action stays on the same Hub under /api/login.
function hubLoginURL(configured: string | undefined, path: string): string {
  return configured ? `/api/login/${path}` : "";
}

const loginOptions: LoginOption[] = [
  {
    name: "github",
    icon: () => <GitHubIcon />,
    label: "Continue with GitHub",
    loginURL: hubLoginURL(process.env["NEXT_PUBLIC_GITHUB_LOGIN_URL"], "as/github/start"),
  },
  {
    name: "google",
    icon: () => <GoogleIcon />,
    label: "Continue with Google",
    loginURL: hubLoginURL(process.env["NEXT_PUBLIC_GOOGLE_LOGIN_URL"], "as/google/start"),
  },
  {
    name: "entra",
    icon: () => <MicrosoftIcon />,
    label: "Continue with Entra ID",
    loginURL: hubLoginURL(process.env["NEXT_PUBLIC_ENTRA_LOGIN_URL"], "as/entra/start"),
  },
  {
    name: "iedon",
    icon: () => (
      <Image width={20} height={20} alt="" src={iedonLoginSVG} />
    ),
    label: "Continue with iEdon",
    loginURL: hubLoginURL(process.env["NEXT_PUBLIC_IEDON_LOGIN_URL"], "as/iedon/start"),
  },
  {
    name: "kioubit",
    icon: () => <KioubitLoginIcon />,
    label: "Continue with Kioubit",
    loginURL: hubLoginURL(process.env["NEXT_PUBLIC_KIOUBIT_LOGIN_URL"], "as/kioubit/start"),
  },
  {
    name: "visitor",
    icon: () => <PersonOutlineRounded />,
    label: "Continue as a visitor",
    loginURL: hubLoginURL(process.env["NEXT_PUBLIC_VISITOR_LOGIN_URL"], "as/visitor"),
  },
];

export default function LoginPage() {
  const active = loginOptions.filter((option) => Boolean(option.loginURL));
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
          <Stack spacing={1.25}>
            {active.length > 0 ? (
              active.map((option) => (
                <Button
                  key={option.name}
                  variant="outlined"
                  size="large"
                  fullWidth
                  startIcon={option.icon()}
                  onClick={() => window.location.assign(option.loginURL)}
                  sx={{ justifyContent: "flex-start", px: 2.5, color: "var(--cp-text)" }}
                >
                  {option.label}
                </Button>
              ))
            ) : (
              <Typography variant="body2" color="text.secondary" textAlign="center">
                No sign-in methods are enabled on this server.
              </Typography>
            )}
          </Stack>
        </Stack>
      </Card>
    </Box>
  );
}
