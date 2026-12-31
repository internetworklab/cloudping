"use client";

import { useState } from "react";
import {
  Avatar,
  Box,
  Divider,
  IconButton,
  ListItemIcon,
  ListItemText,
  Menu,
  MenuItem,
  Tooltip,
  Typography,
} from "@mui/material";
import GitHub from "@mui/icons-material/GitHub";
import LoginRounded from "@mui/icons-material/LoginRounded";
import LogoutRounded from "@mui/icons-material/LogoutRounded";
import PersonOutlineRounded from "@mui/icons-material/PersonOutlineRounded";
import { useBasicProfile } from "@/apis/basicprofile";
import { repoUrl } from "@/lib/site";

function avatarColor(name: string): string {
  let hash = 0;
  for (let index = 0; index < name.length; index += 1) hash = name.charCodeAt(index) + ((hash << 5) - hash);
  return `hsl(${Math.abs(hash) % 360} 52% 46%)`;
}

export function AccountMenu() {
  const { data: profile } = useBasicProfile();
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  const open = Boolean(anchor);
  const username = profile?.username ?? "";

  const signOut = async () => {
    setAnchor(null);
    await fetch("/api/login/exit", { method: "POST" });
    window.location.reload();
  };

  return (
    <>
      <Tooltip title={username ? `Signed in as ${username}` : "Account"}>
        <IconButton
          aria-label="Account"
          aria-haspopup="menu"
          aria-expanded={open}
          onClick={(event) => setAnchor(event.currentTarget)}
        >
          {username ? (
            <Avatar
              sx={{
                width: 26,
                height: 26,
                fontSize: 13,
                fontWeight: 700,
                color: "#fff",
                backgroundColor: avatarColor(username),
              }}
            >
              {username.charAt(0).toUpperCase()}
            </Avatar>
          ) : (
            <PersonOutlineRounded fontSize="small" />
          )}
        </IconButton>
      </Tooltip>
      <Menu
        anchorEl={anchor}
        open={open}
        onClose={() => setAnchor(null)}
        anchorOrigin={{ vertical: "bottom", horizontal: "right" }}
        transformOrigin={{ vertical: "top", horizontal: "right" }}
      >
        <Box sx={{ px: 2, py: 1 }}>
          <Typography variant="caption" color="text.secondary">
            Signed in as
          </Typography>
          <Typography variant="body2" fontWeight={600} noWrap sx={{ maxWidth: 220 }}>
            {username || "Guest"}
          </Typography>
        </Box>
        <Divider />
        {repoUrl && (
          <MenuItem component="a" href={repoUrl} target="_blank" rel="noopener" onClick={() => setAnchor(null)}>
            <ListItemIcon>
              <GitHub fontSize="small" />
            </ListItemIcon>
            <ListItemText>Project on GitHub</ListItemText>
          </MenuItem>
        )}
        {username ? (
          <MenuItem onClick={() => void signOut()}>
            <ListItemIcon>
              <LogoutRounded fontSize="small" />
            </ListItemIcon>
            <ListItemText>Sign out</ListItemText>
          </MenuItem>
        ) : (
          <MenuItem component="a" href="/login" onClick={() => setAnchor(null)}>
            <ListItemIcon>
              <LoginRounded fontSize="small" />
            </ListItemIcon>
            <ListItemText>Sign in</ListItemText>
          </MenuItem>
        )}
      </Menu>
    </>
  );
}

