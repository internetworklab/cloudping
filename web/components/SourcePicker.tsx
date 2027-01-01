"use client";

import { useMemo, useState } from "react";
import {
  Box,
  Button,
  ButtonBase,
  Checkbox,
  Dialog,
  DialogContent,
  DialogTitle,
  InputAdornment,
  Stack,
  TextField,
  Typography,
  useMediaQuery,
  useTheme,
} from "@mui/material";
import ExpandMoreRounded from "@mui/icons-material/ExpandMoreRounded";
import PlaceOutlined from "@mui/icons-material/PlaceOutlined";
import SearchRounded from "@mui/icons-material/SearchRounded";
import type { SourceInfo } from "@/apis/task-types";
import { countLabel, flagEmoji } from "@/lib/format";

// "From" control: one button that summarizes the selection, and a dialog
// (bottom sheet on phones) for the rare case of narrowing it down.

export function SourcePicker(props: {
  sources: SourceInfo[];
  selected: string[];
  loading: boolean;
  error?: string;
  /** Shown instead of the default text when there is nothing to pick. */
  emptyText?: string;
  onChange: (names: string[] | null) => void;
}) {
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState("");
  const theme = useTheme();
  const compact = useMediaQuery(theme.breakpoints.down("sm"));
  const selectedSet = useMemo(() => new Set(props.selected), [props.selected]);
  const filtered = useMemo(() => {
    const needle = query.trim().toLowerCase();
    if (!needle) return props.sources;
    return props.sources.filter((source) =>
      [source.node_name, source.city, source.country_code, source.asn, source.isp].some((value) =>
        value?.toLowerCase().includes(needle),
      ),
    );
  }, [props.sources, query]);

  const total = props.sources.length;
  const summary = props.loading
    ? "Loading locations…"
    : props.error
      ? "Locations unavailable"
      : total === 0
        ? "No locations"
        : props.selected.length === total
          ? `All ${countLabel(total, "location")}`
          : props.selected.length === 0
            ? "No locations"
            : props.selected.length <= 2
              ? props.selected.join(", ")
              : `${props.selected.length} of ${total} locations`;

  const toggle = (name: string) => {
    const next = selectedSet.has(name)
      ? props.selected.filter((item) => item !== name)
      : [...props.selected, name];
    props.onChange(next.length === total ? null : next);
  };

  return (
    <>
      <Button
        variant="outlined"
        onClick={() => setOpen(true)}
        aria-haspopup="dialog"
        startIcon={<PlaceOutlined fontSize="small" />}
        endIcon={<ExpandMoreRounded fontSize="small" />}
        sx={{
          justifyContent: "space-between",
          width: { xs: "100%", sm: "auto" },
          minWidth: { sm: 210 },
          fontWeight: 500,
          color: "var(--cp-text)",
          "& .MuiButton-startIcon": { color: "var(--cp-text-3)" },
        }}
      >
        <Box component="span" sx={{ color: "var(--cp-text-3)", mr: 1 }}>
          From
        </Box>
        <Box component="span" sx={{ overflow: "hidden", textOverflow: "ellipsis", whiteSpace: "nowrap" }}>
          {summary}
        </Box>
      </Button>
      <Dialog
        open={open}
        onClose={() => setOpen(false)}
        fullWidth
        maxWidth="xs"
        slotProps={{
          paper: {
            sx: compact
              ? {
                  position: "fixed",
                  bottom: 0,
                  left: 0,
                  right: 0,
                  m: 0,
                  width: "100%",
                  maxWidth: "100%",
                  maxHeight: "85vh",
                  borderRadius: "16px 16px 0 0",
                }
              : { maxHeight: "80vh" },
          },
        }}
      >
        <DialogTitle sx={{ pb: 1, fontSize: 16, fontWeight: 600 }}>Locations</DialogTitle>
        <DialogContent sx={{ display: "flex", flexDirection: "column", gap: 1.5, pb: 2 }}>
          <TextField
            autoFocus
            placeholder="Search name, city, ASN or ISP"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            slotProps={{
              input: {
                startAdornment: (
                  <InputAdornment position="start">
                    <SearchRounded fontSize="small" />
                  </InputAdornment>
                ),
              },
            }}
          />
          <Stack direction="row" justifyContent="space-between" alignItems="center">
            <Typography variant="caption" color="text.secondary">
              {props.selected.length} of {total} selected
            </Typography>
            <Stack direction="row" spacing={0.5}>
              <Button size="small" onClick={() => props.onChange(null)} disabled={props.selected.length === total}>
                Select all
              </Button>
              <Button size="small" onClick={() => props.onChange([])} disabled={props.selected.length === 0}>
                Clear
              </Button>
            </Stack>
          </Stack>
          <Box className="cp-scroll" sx={{ overflowY: "auto", mx: -1, px: 1, flex: 1, minHeight: 120 }}>
            {props.error && (
              <Typography variant="body2" color="error" sx={{ py: 2 }}>
                {props.error}
              </Typography>
            )}
            {filtered.map((source) => {
              const checked = selectedSet.has(source.node_name);
              const details = [
                [source.city, source.country_code].filter(Boolean).join(", "),
                source.asn,
                source.isp,
              ]
                .filter(Boolean)
                .join(" · ");
              return (
                <ButtonBase
                  key={source.source_id}
                  role="checkbox"
                  aria-checked={checked}
                  onClick={() => toggle(source.node_name)}
                  sx={{
                    display: "flex",
                    alignItems: "center",
                    gap: 1.25,
                    width: "100%",
                    minHeight: 52,
                    textAlign: "left",
                    px: 1,
                    py: 0.75,
                    borderRadius: "10px",
                    "&:hover": { backgroundColor: "var(--cp-surface-2)" },
                  }}
                >
                  <Checkbox size="small" checked={checked} tabIndex={-1} sx={{ p: 0.5, pointerEvents: "none" }} />
                  <Box sx={{ minWidth: 0, flex: 1 }}>
                    <Typography className="cp-mono" sx={{ fontSize: 13, fontWeight: 600 }}>
                      {flagEmoji(source.country_code)} {source.node_name.toUpperCase()}
                    </Typography>
                    {details && (
                      <Typography variant="caption" color="text.secondary" noWrap sx={{ display: "block" }}>
                        {details}
                      </Typography>
                    )}
                  </Box>
                </ButtonBase>
              );
            })}
            {!props.error && filtered.length === 0 && (
              <Typography variant="body2" color="text.secondary" sx={{ py: 3, textAlign: "center" }}>
                {total === 0 ? (props.emptyText ?? "No locations are connected yet.") : `No locations match “${query}”.`}
              </Typography>
            )}
          </Box>
          <Button variant="contained" onClick={() => setOpen(false)}>
            Done
          </Button>
        </DialogContent>
      </Dialog>
    </>
  );
}
