import { sourceSupportsProbe } from "../apis/task-request";
import type { ProbeTransport } from "../apis/task-types";

// Location selection for a probe. A null selection means "every capable
// location"; an explicit selection is only ever narrowed, never widened, so a
// protocol switch can drop incompatible locations but can never add one the
// user did not pick.

export interface SelectableSource {
  node_name: string;
  capabilities: string[];
}

export type SourceSelectionProblem = "none-connected" | "none-capable" | "selection-lost" | "selection-empty";

export interface SourceSelection<T extends SelectableSource = SelectableSource> {
  /** Every location that supports the selected transport. */
  capable: T[];
  /** The locations a Task will run from. */
  selected: string[];
  /** True when "every capable location" was narrowed by the cell limit. */
  capped: boolean;
  /** Why no Task can start from this selection, or undefined when it can. */
  problem?: { reason: SourceSelectionProblem; message: string };
}

export function resolveSourceSelection<T extends SelectableSource>(
  sources: T[],
  selection: string[] | null,
  transport: ProbeTransport,
  probeLabel: string,
  limit: number,
): SourceSelection<T> {
  const capable = sources.filter((source) => sourceSupportsProbe(source.capabilities, transport));
  const maximum = Math.max(1, limit);
  const protocol = transport.toUpperCase();
  const available = new Set(capable.map((source) => source.node_name));
  const selected = selection === null
    ? capable.slice(0, maximum).map((source) => source.node_name)
    : Array.from(new Set(selection)).filter((name) => available.has(name)).slice(0, maximum);
  const capped = selection === null && capable.length > selected.length;
  let problem: SourceSelection<T>["problem"];
  if (sources.length === 0) {
    problem = { reason: "none-connected", message: "No locations are connected yet" };
  } else if (capable.length === 0) {
    problem = { reason: "none-capable", message: `No connected locations support ${protocol} ${probeLabel}` };
  } else if (selected.length === 0) {
    problem = selection !== null && selection.length === 0
      ? { reason: "selection-empty", message: "Select at least one location" }
      : {
        reason: "selection-lost",
        message: `None of your selected locations can run ${protocol} ${probeLabel} right now. Choose locations to continue.`,
      };
  }
  return { capable, selected, capped, problem };
}
