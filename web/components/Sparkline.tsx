"use client";

import type { MatrixSample } from "@/lib/ping";

const BAR = 3;
const GAP = 1.5;
const MAX_BARS = 24;

// One bar per probe: height by RTT, a hollow stub for a lost probe.
export function Sparkline(props: { samples: MatrixSample[]; width?: number; height?: number }) {
  const { width = 46, height = 16 } = props;
  const samples = props.samples.slice(-MAX_BARS);
  if (samples.length === 0) return null;
  const peak = Math.max(1, ...samples.map((sample) => sample.rtt ?? 0));
  const total = samples.length * (BAR + GAP) - GAP;
  return (
    <svg
      width={width}
      height={height}
      viewBox={`0 0 ${total} ${height}`}
      preserveAspectRatio="none"
      aria-hidden="true"
      style={{ display: "block", flexShrink: 0 }}
    >
      {samples.map((sample, index) => {
        const x = index * (BAR + GAP);
        if (!sample.ok || sample.rtt === undefined) {
          return (
            <rect
              key={sample.seq}
              x={x}
              y={height - 3}
              width={BAR}
              height={3}
              rx={1}
              fill="none"
              stroke="currentColor"
              strokeWidth={0.8}
              opacity={0.65}
            />
          );
        }
        const barHeight = Math.max(3, Math.round((sample.rtt / peak) * height));
        return <rect key={sample.seq} x={x} y={height - barHeight} width={BAR} height={barHeight} rx={1} fill="currentColor" />;
      })}
    </svg>
  );
}

