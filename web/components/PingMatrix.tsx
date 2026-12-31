"use client";

import { useMemo, useState } from "react";
import { Box, ButtonBase, IconButton, Stack, Tooltip, Typography } from "@mui/material";
import ArrowDownwardRounded from "@mui/icons-material/ArrowDownwardRounded";
import ArrowUpwardRounded from "@mui/icons-material/ArrowUpwardRounded";
import CheckRounded from "@mui/icons-material/CheckRounded";
import ContentCopyRounded from "@mui/icons-material/ContentCopyRounded";
import SwapHorizRounded from "@mui/icons-material/SwapHorizRounded";
import { useSources } from "@/apis/useSources";
import { Sparkline } from "@/components/Sparkline";
import { latencyBands, latencyColors } from "@/design/latency";
import { flagEmoji, formatLoss, formatRTT } from "@/lib/format";
import {
  matrixToText,
  sortRows,
  type MatrixCell,
  type PingMatrix as PingMatrixModel,
  type SortDirection,
} from "@/lib/ping";

const nextDirection: Record<SortDirection, SortDirection> = { none: "asc", asc: "desc", desc: "none" };

function Legend() {
  return (
    <Stack direction="row" spacing={1.75} alignItems="center" flexWrap="wrap" useFlexGap>
      {latencyBands.map((band) => (
        <Stack key={band.band} direction="row" spacing={0.75} alignItems="center">
          <Box
            sx={{
              width: 10,
              height: 10,
              borderRadius: "3px",
              backgroundColor: band.bg,
              boxShadow: `inset 0 0 0 1px ${band.fg}`,
            }}
          />
          <Typography variant="caption" color="text.secondary">
            {band.label}
          </Typography>
        </Stack>
      ))}
    </Stack>
  );
}

function Cell(props: { cell?: MatrixCell; best: boolean; finished: boolean; onSelect: (cell: MatrixCell) => void }) {
  const { cell, best, finished, onSelect } = props;
  if (!cell || cell.sent === 0) {
    return finished ? (
      <Typography variant="caption" color="text.secondary" sx={{ px: 1.25 }}>
        No data
      </Typography>
    ) : (
      <Box className="cp-pulse" sx={{ height: 44, borderRadius: "10px", backgroundColor: "var(--cp-surface-2)" }} />
    );
  }
  const lost = cell.avg === undefined;
  const colors = latencyColors(cell.avg);
  return (
    <ButtonBase
      onClick={() => onSelect(cell)}
      aria-label={
        lost
          ? `${cell.sourceName} to ${cell.target}: no reply`
          : `${cell.sourceName} to ${cell.target}: average ${formatRTT(cell.avg)} milliseconds, ${formatLoss(cell.lossPercent)} loss`
      }
      sx={{
        display: "flex",
        flexDirection: "column",
        alignItems: "flex-start",
        justifyContent: "center",
        gap: 0.5,
        width: "100%",
        minHeight: 58,
        px: 1.25,
        py: 0.75,
        borderRadius: "10px",
        textAlign: "left",
        color: lost ? "var(--cp-text-3)" : colors.fg,
        backgroundColor: lost ? "transparent" : colors.bg,
        border: lost ? "1px dashed var(--cp-border-strong)" : "1px solid transparent",
        boxShadow: best && !lost ? `inset 0 0 0 1.5px ${colors.fg}` : "none",
        "&:hover": { borderColor: lost ? "var(--cp-text-3)" : colors.fg },
        "&:focus-visible": { outline: "2px solid var(--cp-accent)", outlineOffset: 1 },
      }}
    >
      <Typography className="cp-tabular" sx={{ fontSize: 15, fontWeight: 650, lineHeight: 1.15, color: lost ? "var(--cp-text-2)" : "var(--cp-text)" }}>
        {lost ? (
          "No reply"
        ) : (
          <>
            {formatRTT(cell.avg)}
            <Box component="span" sx={{ ml: 0.5, fontSize: 11.5, fontWeight: 500, color: "var(--cp-text-3)" }}>
              ms
            </Box>
          </>
        )}
      </Typography>
      <Stack direction="row" spacing={1} alignItems="center" sx={{ minHeight: 16 }}>
        <Sparkline samples={cell.samples} />
        {cell.lossPercent > 0 && (
          <Typography
            className="cp-tabular"
            sx={{ fontSize: 11.5, fontWeight: 600, color: cell.lossPercent >= 100 ? "var(--cp-danger)" : "var(--cp-warning)" }}
          >
            {formatLoss(cell.lossPercent)}
            <Box component="span" sx={{ display: { xs: "none", sm: "inline" } }}>
              {" "}loss
            </Box>
          </Typography>
        )}
      </Stack>
    </ButtonBase>
  );
}

// Targets x sources (or transposed). Sticky row headers keep the target
// visible while the source columns scroll on narrow screens.
export function PingMatrix(props: {
  matrix: PingMatrixModel;
  finished: boolean;
  issues: string[];
  onToggleOrientation: () => void;
  onSelectCell: (cell: MatrixCell) => void;
}) {
  const { matrix, finished, issues, onToggleOrientation, onSelectCell } = props;
  const [sort, setSort] = useState<{ columnId?: string; direction: SortDirection }>({ direction: "none" });
  const [copied, setCopied] = useState(false);
  const sources = useSources();
  const sourceMeta = useMemo(
    () => new Map((sources.data ?? []).map((source) => [source.node_name, source])),
    [sources.data],
  );
  const rows = useMemo(() => sortRows(matrix, sort.columnId, sort.direction), [matrix, sort]);
  const sortBy = (columnId: string) =>
    setSort((current) =>
      current.columnId === columnId
        ? { columnId, direction: nextDirection[current.direction] }
        : { columnId, direction: "asc" },
    );
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(matrixToText(matrix, rows));
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1600);
    } catch {
      // Clipboard access can be denied; the matrix stays readable on screen.
    }
  };
  const corner = matrix.orientation === "targets-rows" ? "Target" : "Source";

  return (
    <Box>
      <Stack
        direction="row"
        spacing={1}
        alignItems="center"
        justifyContent="space-between"
        sx={{ mb: 1.5 }}
      >
        <Legend />
        <Stack direction="row" spacing={0.5} alignItems="center">
          <Tooltip title="Copy as text">
            <IconButton aria-label="Copy matrix as text" onClick={() => void copy()}>
              {copied ? <CheckRounded fontSize="small" sx={{ color: "var(--cp-success)" }} /> : <ContentCopyRounded fontSize="small" />}
            </IconButton>
          </Tooltip>
          <Tooltip title="Swap rows and columns">
            <IconButton aria-label="Swap rows and columns" onClick={onToggleOrientation}>
              <SwapHorizRounded fontSize="small" />
            </IconButton>
          </Tooltip>
        </Stack>
      </Stack>

      <Box
        className="cp-scroll"
        sx={{ overflowX: "auto", border: "1px solid var(--cp-border)", borderRadius: "12px" }}
      >
        <Box
          component="table"
          sx={{
            width: "100%",
            borderCollapse: "separate",
            borderSpacing: 0,
            "& th, & td": { p: 0.75, borderBottom: "1px solid var(--cp-border)", verticalAlign: "middle" },
            "& tbody tr:last-child th, & tbody tr:last-child td": { borderBottom: 0 },
          }}
        >
          <Box component="thead">
            <Box component="tr">
              <Box
                component="th"
                scope="col"
                sx={{
                  position: "sticky",
                  left: 0,
                  zIndex: 2,
                  minWidth: 140,
                  px: 1.5,
                  py: 1,
                  textAlign: "left",
                  backgroundColor: "var(--cp-surface)",
                  borderRight: "1px solid var(--cp-border)",
                }}
              >
                <ButtonBase
                  onClick={() => setSort({ direction: "none" })}
                  aria-label="Restore the original order"
                  sx={{ borderRadius: "6px", fontSize: 12, fontWeight: 600, color: "var(--cp-text-3)" }}
                >
                  {corner}
                </ButtonBase>
              </Box>
              {matrix.cols.map((col) => {
                const meta = matrix.orientation === "targets-rows" ? sourceMeta.get(col.label) : undefined;
                const active = sort.columnId === col.id && sort.direction !== "none";
                return (
                  <Box component="th" key={col.id} scope="col" sx={{ minWidth: 118, textAlign: "left" }}>
                    <ButtonBase
                      onClick={() => sortBy(col.id)}
                      aria-label={`Sort by ${col.label}`}
                      sx={{
                        display: "flex",
                        alignItems: "center",
                        gap: 0.5,
                        px: 0.75,
                        py: 0.25,
                        borderRadius: "6px",
                        textAlign: "left",
                        "&:hover": { backgroundColor: "var(--cp-surface-2)" },
                      }}
                    >
                      <Box sx={{ minWidth: 0 }}>
                        <Typography className="cp-mono" sx={{ fontSize: 12, fontWeight: 600, lineHeight: 1.3 }}>
                          {col.label.toUpperCase()}
                        </Typography>
                        {meta && (
                          <Typography variant="caption" color="text.secondary" noWrap sx={{ display: "block", lineHeight: 1.3 }}>
                            {flagEmoji(meta.country_code)} {meta.city ?? meta.country_code ?? ""}
                          </Typography>
                        )}
                      </Box>
                      {active &&
                        (sort.direction === "asc" ? (
                          <ArrowUpwardRounded sx={{ fontSize: 14, color: "var(--cp-accent)" }} />
                        ) : (
                          <ArrowDownwardRounded sx={{ fontSize: 14, color: "var(--cp-accent)" }} />
                        ))}
                    </ButtonBase>
                  </Box>
                );
              })}
            </Box>
          </Box>
          <Box component="tbody">
            {rows.map((row) => (
              <Box component="tr" key={row.id}>
                <Box
                  component="th"
                  scope="row"
                  sx={{
                    position: "sticky",
                    left: 0,
                    zIndex: 1,
                    px: 1.5,
                    textAlign: "left",
                    backgroundColor: "var(--cp-surface)",
                    borderRight: "1px solid var(--cp-border)",
                  }}
                >
                  <Typography className="cp-mono" sx={{ fontSize: 13, fontWeight: 600, overflowWrap: "anywhere" }}>
                    {row.label}
                  </Typography>
                </Box>
                {matrix.cols.map((col) => {
                  const cell = matrix.at(row.id, col.id);
                  return (
                    <Box component="td" key={col.id}>
                      <Cell
                        cell={cell}
                        best={Boolean(cell && matrix.best.has(cell.key))}
                        finished={finished}
                        onSelect={onSelectCell}
                      />
                    </Box>
                  );
                })}
              </Box>
            ))}
          </Box>
        </Box>
      </Box>

      <Stack
        direction="row"
        spacing={2}
        alignItems="center"
        justifyContent="space-between"
        flexWrap="wrap"
        useFlexGap
        sx={{ mt: 1.25 }}
      >
        <Typography variant="caption" color="text.secondary" className="cp-tabular">
          {matrix.totals.started} of {matrix.totals.cells} cells reporting
          {matrix.totals.avg !== undefined ? ` · overall average ${formatRTT(matrix.totals.avg)} ms` : ""}
          {matrix.totals.started > 0 ? ` · ${formatLoss(matrix.totals.lossPercent)} average loss` : ""}
        </Typography>
        {issues.length > 0 && (
          <Typography variant="caption" color="text.secondary" title={issues.slice(0, 5).join("\n")}>
            {issues.length} event{issues.length === 1 ? "" : "s"} could not be interpreted
          </Typography>
        )}
      </Stack>
    </Box>
  );
}
