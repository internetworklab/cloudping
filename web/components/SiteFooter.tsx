"use client";

import { Box, Link, Stack, Typography } from "@mui/material";
import GitHub from "@mui/icons-material/GitHub";
import StarBorderRounded from "@mui/icons-material/StarBorderRounded";
import { useQuery } from "@tanstack/react-query";
import { getRepo } from "@/apis/getrepo";
import { repoName, repoOwner, repoUrl, siteName } from "@/lib/site";

export function SiteFooter() {
  const { data } = useQuery({
    queryKey: ["repo", repoOwner, repoName],
    queryFn: () => getRepo(repoOwner, repoName),
    enabled: Boolean(repoOwner && repoName),
    staleTime: Infinity,
    gcTime: Infinity,
    retry: false,
  });
  const stars = typeof data?.stargazers_count === "number" ? data.stargazers_count : undefined;
  return (
    <Box component="footer" sx={{ borderTop: "1px solid var(--cp-border)", py: 3, mt: 6 }}>
      <Stack
        direction={{ xs: "column", sm: "row" }}
        spacing={1.5}
        alignItems={{ sm: "center" }}
        justifyContent="space-between"
        sx={{ maxWidth: 1280, mx: "auto", px: { xs: 2, sm: 3 } }}
      >
        <Typography variant="caption" color="text.secondary">
          {siteName} · Ping and traceroute from distributed locations
        </Typography>
        {repoUrl && (
          <Stack direction="row" spacing={2.5} alignItems="center">
            <Link
              href={repoUrl}
              target="_blank"
              rel="noopener"
              color="text.secondary"
              sx={{ display: "inline-flex", alignItems: "center", gap: 0.5, fontSize: 12.5 }}
            >
              <GitHub sx={{ fontSize: 16 }} />
              GitHub
            </Link>
            {stars !== undefined && (
              <Link
                href={data?.html_url ?? repoUrl}
                target="_blank"
                rel="noopener"
                color="text.secondary"
                className="cp-tabular"
                sx={{ display: "inline-flex", alignItems: "center", gap: 0.5, fontSize: 12.5 }}
              >
                <StarBorderRounded sx={{ fontSize: 16 }} />
                {stars}
              </Link>
            )}
          </Stack>
        )}
      </Stack>
    </Box>
  );
}

