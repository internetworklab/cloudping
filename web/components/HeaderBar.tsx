"use client";

import { Box, Tooltip, Link, Paper } from "@mui/material";
import GitHubIcon from "@mui/icons-material/GitHub";
import { ModeSelector } from "@/components/ModeSelector";
import { Fragment } from "react";
import { GiveUsAStar } from "./GiveUsAStar";
import { AvatarIconMenu } from "./AvatarIconMenu";

export function HeaderBar() {
  const repoAddr = process.env["NEXT_PUBLIC_GITHUB_REPO"];
  const repoOwner = process.env["NEXT_PUBLIC_REPO_OWNER"];
  const repoName = process.env["NEXT_PUBLIC_REPO_NAME"];

  return (
    <Fragment>
      <Paper
        sx={{
          position: "fixed",
          top: 0,
          left: 0,
          width: "100%",
          paddingLeft: 2,
          paddingRight: 2,
          paddingTop: 1,
          paddingBottom: 1,
          display: "flex",
          justifyContent: "space-between",
          alignItems: "center",
          flexWrap: "wrap",
          gap: 1,
          zIndex: 1,
        }}
      >
        <Box sx={{ display: "flex", alignItems: "center", gap: 3 }}>
          {repoAddr !== "" && (
            <Tooltip title="Go to Project's Github Page">
              <Link
                underline="hover"
                href={repoAddr}
                target="_blank"
                variant="caption"
                sx={{ display: "flex", alignItems: "center", gap: 0.5 }}
              >
                <GitHubIcon />
                Project
              </Link>
            </Tooltip>
          )}
          {repoOwner && repoName && (
            <GiveUsAStar repoOwner={repoOwner} repoName={repoName} />
          )}

        </Box>
        <Box
          sx={{
            display: "flex",
            alignItems: "center",
            flexWrap: "wrap",
            gap: 1,
          }}
        >
          <ModeSelector />
          <AvatarIconMenu />
        </Box>
      </Paper>
    </Fragment>
  );
}
