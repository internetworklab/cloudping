import type { PingCellResult, PingResults } from "../apis/task-results";
import type { Task } from "../apis/task-types";
import { formatLoss, formatRTT } from "./format";

// Matrix model for a Ping Task: targets x sources, or transposed.
// Pure functions so the view stays declarative and the logic stays testable.

export type MatrixOrientation = "targets-rows" | "sources-rows";
export type SortDirection = "asc" | "desc" | "none";

export interface MatrixSample { seq: number; rtt?: number; ok: boolean }

export interface MatrixCell {
  key: string;
  sourceId: string;
  sourceName: string;
  targetId: string;
  target: string;
  samples: MatrixSample[];
  sent: number;
  received: number;
  lossPercent: number;
  min?: number;
  avg?: number;
  max?: number;
  /** The aggregated cell behind this matrix cell, for the detail view. */
  raw: PingCellResult;
}

export interface MatrixAxis { id: string; label: string }

export interface PingMatrix {
  orientation: MatrixOrientation;
  rows: MatrixAxis[];
  cols: MatrixAxis[];
  cells: Map<string, MatrixCell>;
  /** Cell at a row/column pair, independent of the current orientation. */
  at(rowId: string, colId: string): MatrixCell | undefined;
  /** Keys of the fastest cell in each row. */
  best: Set<string>;
  /** Expected samples per cell; -1 for continuous Tasks. */
  expectedSamples: number;
  totals: { cells: number; started: number; avg?: number; lossPercent: number };
}

export function cellKey(sourceId: string, targetId: string): string {
  return `${sourceId}|${targetId}`;
}

function toCell(cell: PingCellResult): MatrixCell {
  const samples: MatrixSample[] = cell.samples.map((sample) => {
    const rtts = sample.replies
      .map((reply) => reply.rttMS)
      .filter((rtt): rtt is number => typeof rtt === "number" && Number.isFinite(rtt));
    return { seq: sample.sampleSeq, rtt: rtts.length ? Math.min(...rtts) : undefined, ok: sample.replies.length > 0 };
  });
  return {
    key: cellKey(cell.source.source_id, cell.target.target_id),
    sourceId: cell.source.source_id,
    sourceName: cell.source.node_name,
    targetId: cell.target.target_id,
    target: cell.target.input,
    samples,
    sent: samples.length,
    received: cell.receivedSamples,
    lossPercent: cell.lossPercent,
    min: cell.minRTT,
    avg: cell.avgRTT,
    max: cell.maxRTT,
    raw: cell,
  };
}

export function buildPingMatrix(task: Task, results: PingResults, orientation: MatrixOrientation): PingMatrix {
  const sources: MatrixAxis[] = task.plan.sources.map((source) => ({ id: source.source_id, label: source.node_name }));
  const targets: MatrixAxis[] = task.plan.targets.map((target) => ({ id: target.target_id, label: target.input }));
  const cells = new Map<string, MatrixCell>();
  for (const cell of results.cells) cells.set(cellKey(cell.source.source_id, cell.target.target_id), toCell(cell));

  const rows = orientation === "targets-rows" ? targets : sources;
  const cols = orientation === "targets-rows" ? sources : targets;
  const at = (rowId: string, colId: string) =>
    cells.get(orientation === "targets-rows" ? cellKey(colId, rowId) : cellKey(rowId, colId));

  const best = new Set<string>();
  for (const row of rows) {
    const answered = cols
      .map((col) => at(row.id, col.id))
      .filter((cell): cell is MatrixCell => cell?.avg !== undefined);
    if (answered.length === 0) continue;
    const averages = answered.map((cell) => cell.avg as number);
    const fastest = Math.min(...averages);
    // A row where every location is equally fast has nothing to single out.
    if (fastest === Math.max(...averages)) continue;
    for (const cell of answered) if (cell.avg === fastest) best.add(cell.key);
  }

  const started = Array.from(cells.values()).filter((cell) => cell.sent > 0);
  const withRTT = started.filter((cell) => cell.avg !== undefined);
  return {
    orientation,
    rows,
    cols,
    cells,
    at,
    best,
    expectedSamples: task.plan.effective.count,
    totals: {
      cells: cells.size,
      started: started.length,
      avg: withRTT.length ? withRTT.reduce((sum, cell) => sum + (cell.avg ?? 0), 0) / withRTT.length : undefined,
      lossPercent: started.length ? started.reduce((sum, cell) => sum + cell.lossPercent, 0) / started.length : 0,
    },
  };
}

/** Rows ordered by one column. Cells without a reply always sort last. */
export function sortRows(matrix: PingMatrix, columnId: string | undefined, direction: SortDirection): MatrixAxis[] {
  if (!columnId || direction === "none") return matrix.rows;
  const latency = (row: MatrixAxis) => matrix.at(row.id, columnId)?.avg ?? Number.POSITIVE_INFINITY;
  return [...matrix.rows].sort((a, b) => {
    const left = latency(a);
    const right = latency(b);
    const leftMissing = left === Number.POSITIVE_INFINITY;
    const rightMissing = right === Number.POSITIVE_INFINITY;
    if (leftMissing !== rightMissing) return leftMissing ? 1 : -1;
    if (left !== right) return direction === "asc" ? left - right : right - left;
    return a.label.localeCompare(b.label);
  });
}

/** Tab-separated text of the matrix for pasting into tickets and chats. */
export function matrixToText(matrix: PingMatrix, rows: MatrixAxis[] = matrix.rows): string {
  const header = [matrix.orientation === "targets-rows" ? "Target" : "Source", ...matrix.cols.map((col) => col.label.toUpperCase())];
  const lines = [header.join("\t")];
  for (const row of rows) {
    const values = matrix.cols.map((col) => {
      const cell = matrix.at(row.id, col.id);
      if (!cell || cell.sent === 0) return "…";
      if (cell.avg === undefined) return "no reply";
      const loss = cell.lossPercent > 0 ? ` (${formatLoss(cell.lossPercent)} loss)` : "";
      return `${formatRTT(cell.avg)} ms${loss}`;
    });
    lines.push([row.label, ...values].join("\t"));
  }
  return lines.join("\n");
}
